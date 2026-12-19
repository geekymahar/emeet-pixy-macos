// macOS implementation of bridge.h.
//
// Protocol constants (vendor and product IDs, HID report layout, mode bytes)
// come from LarsArtmann/emeet-pixyd (MIT, Copyright (c) 2026 Lars Artmann):
// docs/hid-protocol.md and hid.go. The UVC requests are the standard USB
// Video Class camera-terminal controls. Each one was checked on hardware;
// see docs/hardware/verification.md.

#import <AppKit/AppKit.h>
#import <Carbon/Carbon.h>
#import <CoreAudio/CoreAudio.h>
#import <CoreMediaIO/CMIOHardware.h>
#import <Foundation/Foundation.h>
#import <IOKit/IOCFPlugIn.h>
#import <IOKit/IOMessage.h>
#import <IOKit/hid/IOHIDManager.h>
#import <IOKit/pwr_mgt/IOPMLib.h>
#import <IOKit/usb/IOUSBLib.h>

#import "bridge.h"

extern void pixyGoEvent(int kind); // implemented in Go
extern void pixyGoMenu(int tag);   // implemented in Go

static const int kVendor = 0x328f;
// Only 0x00c0 has been tested on hardware. The others share the protocol
// according to upstream and stay listed so they are recognised.
static const int kProducts[] = {0x00c0, 0x0118, 0x0101};
static const int kProductCount = sizeof(kProducts) / sizeof(kProducts[0]);

static int mapIOReturn(IOReturn r) {
    if (r == kIOReturnSuccess) return PIXY_OK;
    if (r == kIOReturnExclusiveAccess) return PIXY_ERR_BUSY;
    if (r == kIOReturnNoDevice || r == kIOReturnNotAttached) return PIXY_ERR_NOT_FOUND;
    return PIXY_ERR_IO;
}

// ------------------------------------------------------------------ USB / UVC

static io_service_t usbFind(int *pid) {
    for (int i = 0; i < kProductCount; i++) {
        CFMutableDictionaryRef m = IOServiceMatching("IOUSBHostDevice");
        if (!m) return 0;
        int v = kVendor, p = kProducts[i];
        CFNumberRef nv = CFNumberCreate(NULL, kCFNumberIntType, &v);
        CFNumberRef np = CFNumberCreate(NULL, kCFNumberIntType, &p);
        CFDictionarySetValue(m, CFSTR("idVendor"), nv);
        CFDictionarySetValue(m, CFSTR("idProduct"), np);
        CFRelease(nv);
        CFRelease(np);
        io_service_t s = IOServiceGetMatchingService(kIOMainPortDefault, m); // consumes m
        if (s) {
            if (pid) *pid = p;
            return s;
        }
    }
    return 0;
}

int pixy_present(int *product_id) {
    io_service_t s = usbFind(product_id);
    if (!s) return PIXY_ERR_NOT_FOUND;
    IOObjectRelease(s);
    return PIXY_OK;
}

typedef struct {
    IOUSBDeviceInterface **dev;
    IOUSBInterfaceInterface **vc;
    uint8_t vcInterface;
    uint8_t cameraTerminal;
    bool hasPanTilt;
    uint32_t ctControls;
    uint8_t processingUnit;
    uint32_t puControls;
} Uvc;

static void uvcClose(Uvc *u) {
    if (u->vc) (*u->vc)->Release(u->vc);
    if (u->dev) (*u->dev)->Release(u->dev);
    u->vc = NULL;
    u->dev = NULL;
}

static int uvcOpen(Uvc *u) {
    memset(u, 0, sizeof(*u));
    io_service_t svc = usbFind(NULL);
    if (!svc) return PIXY_ERR_NOT_FOUND;

    IOCFPlugInInterface **plug = NULL;
    SInt32 score = 0;
    kern_return_t kr = IOCreatePlugInInterfaceForService(svc, kIOUSBDeviceUserClientTypeID, kIOCFPlugInInterfaceID, &plug, &score);
    IOObjectRelease(svc);
    if (kr != KERN_SUCCESS || !plug) return PIXY_ERR_IO;
    (*plug)->QueryInterface(plug, CFUUIDGetUUIDBytes(kIOUSBDeviceInterfaceID), (LPVOID *)&u->dev);
    (*plug)->Release(plug);
    if (!u->dev) return PIXY_ERR_IO;

    // Find the camera terminal in the VideoControl interface descriptor.
    IOUSBConfigurationDescriptorPtr cfg = NULL;
    if ((*u->dev)->GetConfigurationDescriptorPtr(u->dev, 0, &cfg) != kIOReturnSuccess || !cfg) {
        uvcClose(u);
        return PIXY_ERR_IO;
    }
    const uint8_t *p = (const uint8_t *)cfg;
    const uint8_t *end = p + USBToHostWord(cfg->wTotalLength);
    bool inVC = false;
    while (p + 2 <= end && p[0] >= 2 && p + p[0] <= end) {
        if (p[1] == 0x04 && p[0] >= 9) {
            inVC = (p[5] == 0x0E && p[6] == 0x01);
            if (inVC) u->vcInterface = p[2];
        } else if (inVC && p[1] == 0x24 && p[2] == 0x02 && p[0] >= 15 && (p[4] | (p[5] << 8)) == 0x0201) {
            u->cameraTerminal = p[3];
            // bmControls bit 11: pan/tilt absolute.
            u->hasPanTilt = p[14] >= 2 && p[0] >= 17 && (p[16] & 0x08);
            for (uint8_t i = 0; i < p[14] && i < 3 && 15 + i < p[0]; i++) u->ctControls |= (uint32_t)p[15 + i] << (8 * i);
        } else if (inVC && p[1] == 0x24 && p[2] == 0x05 && p[0] >= 10) {
            // Processing unit: bUnitID, bSourceID, wMaxMultiplier, bControlSize, bmControls.
            u->processingUnit = p[3];
            for (uint8_t i = 0; i < p[7] && i < 3 && 8 + i < p[0]; i++) u->puControls |= (uint32_t)p[8 + i] << (8 * i);
        }
        p += p[0];
    }
    if (!u->cameraTerminal || !u->hasPanTilt) {
        uvcClose(u);
        return PIXY_ERR_NOT_FOUND;
    }

    IOUSBFindInterfaceRequest req = {0x0E, 0x01, kIOUSBFindInterfaceDontCare, kIOUSBFindInterfaceDontCare};
    io_iterator_t it = 0;
    if ((*u->dev)->CreateInterfaceIterator(u->dev, &req, &it) == kIOReturnSuccess) {
        io_service_t isvc = IOIteratorNext(it);
        if (isvc) {
            IOCFPlugInInterface **iplug = NULL;
            if (IOCreatePlugInInterfaceForService(isvc, kIOUSBInterfaceUserClientTypeID, kIOCFPlugInInterfaceID, &iplug, &score) == KERN_SUCCESS && iplug) {
                (*iplug)->QueryInterface(iplug, CFUUIDGetUUIDBytes(kIOUSBInterfaceInterfaceID), (LPVOID *)&u->vc);
                (*iplug)->Release(iplug);
            }
            IOObjectRelease(isvc);
        }
        IOObjectRelease(it);
    }
    if (!u->vc) {
        uvcClose(u);
        return PIXY_ERR_IO;
    }
    return PIXY_OK;
}

enum { kSetCur = 0x01, kGetCur = 0x81, kGetMin = 0x82, kGetMax = 0x83, kGetDef = 0x87 };
static const uint8_t kPanTiltAbsolute = 0x0D;

// One pan/tilt control transfer on the VideoControl interface. The interface
// is not opened or claimed, so the system camera driver keeps working.
static IOReturn uvcPanTilt(Uvc *u, uint8_t request, int32_t *pan, int32_t *tilt) {
    uint8_t b[8] = {0};
    if (request == kSetCur) {
        OSWriteLittleInt32(b, 0, (uint32_t)*pan);
        OSWriteLittleInt32(b, 4, (uint32_t)*tilt);
    }
    IOUSBDevRequest r = {0};
    r.bmRequestType = (request & 0x80) ? 0xA1 : 0x21;
    r.bRequest = request;
    r.wValue = (uint16_t)(kPanTiltAbsolute << 8);
    r.wIndex = (uint16_t)((u->cameraTerminal << 8) | u->vcInterface);
    r.wLength = sizeof(b);
    r.pData = b;
    IOReturn kr = (*u->vc)->ControlRequest(u->vc, 0, &r);
    if (kr == kIOReturnSuccess && request != kSetCur) {
        *pan = (int32_t)OSReadLittleInt32(b, 0);
        *tilt = (int32_t)OSReadLittleInt32(b, 4);
    }
    return kr;
}

static int ptzRead(Uvc *u, pixy_ptz *out) {
    IOReturn kr = uvcPanTilt(u, kGetMin, &out->pan_min, &out->tilt_min);
    if (kr == kIOReturnSuccess) kr = uvcPanTilt(u, kGetMax, &out->pan_max, &out->tilt_max);
    if (kr == kIOReturnSuccess) kr = uvcPanTilt(u, kGetCur, &out->pan, &out->tilt);
    return mapIOReturn(kr);
}

int pixy_ptz_get(pixy_ptz *out) {
    Uvc u;
    int rc = uvcOpen(&u);
    if (rc != PIXY_OK) return rc;
    rc = ptzRead(&u, out);
    uvcClose(&u);
    return rc;
}

int pixy_ptz_set(int32_t pan, int32_t tilt) {
    Uvc u;
    int rc = uvcOpen(&u);
    if (rc != PIXY_OK) return rc;
    pixy_ptz lim;
    rc = ptzRead(&u, &lim);
    if (rc == PIXY_OK) {
        if (lim.pan_min > lim.pan_max || lim.tilt_min > lim.tilt_max) {
            rc = PIXY_ERR_IO; // limits make no sense: refuse to move
        } else {
            if (pan < lim.pan_min) pan = lim.pan_min;
            if (pan > lim.pan_max) pan = lim.pan_max;
            if (tilt < lim.tilt_min) tilt = lim.tilt_min;
            if (tilt > lim.tilt_max) tilt = lim.tilt_max;
            rc = mapIOReturn(uvcPanTilt(&u, kSetCur, &pan, &tilt));
        }
    }
    uvcClose(&u);
    return rc;
}

// ------------------------------------------------------- picture controls
//
// Standard UVC controls of the processing unit (USB Video Class 1.5, section
// 4.2.2.3) and of the camera terminal (section 4.2.2.1). Only the controls
// in this table can be reached, and each only if the camera's descriptor
// says it has it.

enum { kKindRange, kKindBool, kKindAEMode, kKindPowerLine };

typedef struct {
    bool terminal;    // camera terminal (true) or processing unit (false)
    uint8_t selector; // control selector
    uint8_t bit;      // bit in the unit's bmControls that says it exists
    uint8_t len;      // bytes of data: 1, 2 or 4
    bool isSigned;
    uint8_t kind;
} PuControl;

static const PuControl kPu[PIXY_PIC_COUNT] = {
    [PIXY_PIC_BRIGHTNESS] = {false, 0x02, 0, 2, true, kKindRange},
    [PIXY_PIC_CONTRAST] = {false, 0x03, 1, 2, false, kKindRange},
    [PIXY_PIC_SATURATION] = {false, 0x07, 3, 2, false, kKindRange},
    [PIXY_PIC_SHARPNESS] = {false, 0x08, 4, 2, false, kKindRange},
    [PIXY_PIC_BACKLIGHT] = {false, 0x01, 8, 2, false, kKindRange},
    [PIXY_PIC_ZOOM] = {true, 0x0B, 9, 2, false, kKindRange},           // CT_ZOOM_ABSOLUTE, 4.2.2.1.12
    [PIXY_PIC_FOCUS_AUTO] = {true, 0x08, 17, 1, false, kKindBool},     // CT_FOCUS_AUTO, 4.2.2.1.9
    [PIXY_PIC_FOCUS] = {true, 0x06, 5, 2, false, kKindRange},          // CT_FOCUS_ABSOLUTE, 4.2.2.1.6
    [PIXY_PIC_EXPOSURE_AUTO] = {true, 0x02, 1, 1, false, kKindAEMode}, // CT_AE_MODE, 4.2.2.1.2
    [PIXY_PIC_EXPOSURE] = {true, 0x04, 3, 4, false, kKindRange},       // CT_EXPOSURE_TIME_ABSOLUTE, 4.2.2.1.4
    [PIXY_PIC_GAIN] = {false, 0x04, 9, 2, false, kKindRange},          // PU_GAIN, 4.2.2.3.5
    [PIXY_PIC_WHITE_AUTO] = {false, 0x0B, 12, 1, false, kKindBool},    // PU_WHITE_BALANCE_TEMPERATURE_AUTO, 4.2.2.3.12
    [PIXY_PIC_WHITE] = {false, 0x0A, 6, 2, false, kKindRange},         // PU_WHITE_BALANCE_TEMPERATURE, 4.2.2.3.11
    [PIXY_PIC_HUE] = {false, 0x06, 2, 2, true, kKindRange},            // PU_HUE, 4.2.2.3.7
    [PIXY_PIC_GAMMA] = {false, 0x09, 5, 2, false, kKindRange},         // PU_GAMMA, 4.2.2.3.10
    [PIXY_PIC_FLICKER] = {false, 0x05, 10, 1, false, kKindPowerLine},  // PU_POWER_LINE_FREQUENCY, 4.2.2.3.6
};

enum { kGetRes = 0x84 };

// One raw request for a control. v is in the device's own encoding.
static IOReturn puReq(Uvc *u, uint8_t request, const PuControl *c, int32_t *v) {
    uint8_t b[4] = {0};
    if (request == kSetCur) {
        if (c->len == 1) b[0] = (uint8_t)*v;
        if (c->len == 2) OSWriteLittleInt16(b, 0, (uint16_t)*v);
        if (c->len == 4) OSWriteLittleInt32(b, 0, (uint32_t)*v);
    }
    IOUSBDevRequest r = {0};
    r.bmRequestType = (request & 0x80) ? 0xA1 : 0x21;
    r.bRequest = request;
    r.wValue = (uint16_t)(c->selector << 8);
    r.wIndex = (uint16_t)(((c->terminal ? u->cameraTerminal : u->processingUnit) << 8) | u->vcInterface);
    r.wLength = c->len;
    r.pData = b;
    IOReturn kr = (*u->vc)->ControlRequest(u->vc, 0, &r);
    if (kr == kIOReturnSuccess && request != kSetCur) {
        if (c->len == 1) *v = b[0];
        if (c->len == 2) {
            uint16_t raw = OSReadLittleInt16(b, 0);
            *v = c->isSigned ? (int32_t)(int16_t)raw : (int32_t)raw;
        }
        if (c->len == 4) *v = (int32_t)OSReadLittleInt32(b, 0);
    }
    return kr;
}

static int puOpen(Uvc *u, int control, const PuControl **c) {
    if (control < 1 || control >= PIXY_PIC_COUNT) return PIXY_ERR_ARG;
    int rc = uvcOpen(u);
    if (rc != PIXY_OK) return rc;
    *c = &kPu[control];
    uint32_t have = (*c)->terminal ? u->ctControls : u->puControls;
    if (!((*c)->terminal ? u->cameraTerminal : u->processingUnit) || !(have & (1u << (*c)->bit))) {
        uvcClose(u);
        return PIXY_ERR_NOT_FOUND;
    }
    return PIXY_OK;
}

// The auto-exposure mode is a bit mask: 1 manual, 2 auto, 4 shutter
// priority, 8 aperture priority. It is shown as 0 (by hand) or 1 (automatic).
static int32_t aeIsAuto(int32_t raw) { return raw == 1 ? 0 : 1; }

static int puRead(Uvc *u, const PuControl *c, pixy_range *out) {
    IOReturn kr;
    switch (c->kind) {
    case kKindBool:
        out->min = 0;
        out->max = 1;
        kr = puReq(u, kGetCur, c, &out->cur);
        if (kr == kIOReturnSuccess && puReq(u, kGetDef, c, &out->def) != kIOReturnSuccess) out->def = 1;
        out->cur = out->cur ? 1 : 0;
        out->def = out->def ? 1 : 0;
        break;
    case kKindAEMode:
        out->min = 0;
        out->max = 1;
        kr = puReq(u, kGetCur, c, &out->cur);
        if (kr == kIOReturnSuccess) {
            int32_t def = 0;
            out->def = puReq(u, kGetDef, c, &def) == kIOReturnSuccess ? aeIsAuto(def) : 1;
            out->cur = aeIsAuto(out->cur);
        }
        break;
    case kKindPowerLine:
        // Off, 50 Hz, 60 Hz. Cameras need not answer GET_MIN and GET_MAX here;
        // one that does says which of the three it has.
        out->min = 0;
        out->max = 2;
        {
            int32_t lo = 0, hi = 2;
            if (puReq(u, kGetMin, c, &lo) == kIOReturnSuccess && puReq(u, kGetMax, c, &hi) == kIOReturnSuccess &&
                lo >= 0 && hi <= 2 && lo <= hi) {
                out->min = lo;
                out->max = hi;
            }
        }
        kr = puReq(u, kGetCur, c, &out->cur);
        if (kr == kIOReturnSuccess && puReq(u, kGetDef, c, &out->def) != kIOReturnSuccess) out->def = out->cur;
        break;
    default:
        kr = puReq(u, kGetMin, c, &out->min);
        if (kr == kIOReturnSuccess) kr = puReq(u, kGetMax, c, &out->max);
        if (kr == kIOReturnSuccess) kr = puReq(u, kGetDef, c, &out->def);
        if (kr == kIOReturnSuccess) kr = puReq(u, kGetCur, c, &out->cur);
    }
    return mapIOReturn(kr);
}

int pixy_picture_get(int control, pixy_range *out) {
    Uvc u;
    const PuControl *c = NULL;
    int rc = puOpen(&u, control, &c);
    if (rc != PIXY_OK) return rc;
    rc = puRead(&u, c, out);
    uvcClose(&u);
    return rc;
}

int pixy_picture_set(int control, int32_t value) {
    Uvc u;
    const PuControl *c = NULL;
    int rc = puOpen(&u, control, &c);
    if (rc != PIXY_OK) return rc;
    pixy_range r;
    rc = puRead(&u, c, &r);
    if (rc == PIXY_OK) {
        if (r.min > r.max) {
            rc = PIXY_ERR_IO; // range makes no sense: refuse to write
        } else {
            if (value < r.min) value = r.min;
            if (value > r.max) value = r.max;
            if (c->kind == kKindAEMode) {
                // By hand is mode 1. Automatic is a mode the camera says it
                // supports (GET_RES): aperture priority, else full auto,
                // else shutter priority.
                int32_t modes = 0;
                if (value == 0) {
                    value = 1;
                } else if (puReq(&u, kGetRes, c, &modes) != kIOReturnSuccess) {
                    rc = PIXY_ERR_IO;
                } else {
                    value = (modes & 8) ? 8 : (modes & 2) ? 2 : (modes & 4) ? 4 : 0;
                    if (!value) rc = PIXY_ERR_IO;
                }
            }
            if (rc == PIXY_OK) rc = mapIOReturn(puReq(&u, kSetCur, c, &value));
        }
    }
    uvcClose(&u);
    return rc;
}

// ------------------------------------------------------------------ HID

static const uint8_t kReportID = 0x09;
enum { kReportLen = 32 };

typedef struct {
    IOHIDManagerRef mgr;
    IOHIDDeviceRef dev; // owned by mgr
} Hid;

static void hidClose(Hid *h) {
    if (h->dev) IOHIDDeviceClose(h->dev, kIOHIDOptionsTypeNone);
    if (h->mgr) CFRelease(h->mgr);
    h->dev = NULL;
    h->mgr = NULL;
}

static int hidOpen(Hid *h) {
    memset(h, 0, sizeof(*h));
    h->mgr = IOHIDManagerCreate(kCFAllocatorDefault, kIOHIDOptionsTypeNone);
    if (!h->mgr) return PIXY_ERR_IO;
    NSMutableArray *matches = [NSMutableArray array];
    for (int i = 0; i < kProductCount; i++) {
        [matches addObject:@{@kIOHIDVendorIDKey : @(kVendor), @kIOHIDProductIDKey : @(kProducts[i])}];
    }
    IOHIDManagerSetDeviceMatchingMultiple(h->mgr, (__bridge CFArrayRef)matches);
    NSSet *devs = CFBridgingRelease(IOHIDManagerCopyDevices(h->mgr));
    IOHIDDeviceRef found = NULL;
    for (id d in devs) {
        IOHIDDeviceRef dev = (__bridge IOHIDDeviceRef)d;
        NSNumber *page = (__bridge NSNumber *)IOHIDDeviceGetProperty(dev, CFSTR(kIOHIDPrimaryUsagePageKey));
        if (page.intValue == 0x83) { // the vendor control interface
            found = dev;
            break;
        }
    }
    if (!found) {
        hidClose(h);
        return PIXY_ERR_NOT_FOUND;
    }
    IOReturn r = IOHIDDeviceOpen(found, kIOHIDOptionsTypeNone);
    if (r != kIOReturnSuccess) {
        hidClose(h);
        return mapIOReturn(r);
    }
    h->dev = found;
    return PIXY_OK;
}

static int hidSend(Hid *h, const uint8_t *bytes, size_t n) {
    uint8_t buf[kReportLen] = {0};
    memcpy(buf, bytes, n > kReportLen ? kReportLen : n);
    return mapIOReturn(IOHIDDeviceSetReport(h->dev, kIOHIDReportTypeOutput, kReportID, buf, kReportLen));
}

typedef struct {
    uint8_t want[4];
    bool got;
    uint8_t data[64];
    CFIndex len;
} HidWait;

static void hidInput(void *ctx, IOReturn result, void *sender, IOHIDReportType type, uint32_t reportID, uint8_t *report, CFIndex len) {
    HidWait *w = ctx;
    if (!w || w->got || len < 9 || memcmp(report, w->want, 4) != 0) return;
    w->got = true;
    w->len = len > 64 ? 64 : len;
    memcpy(w->data, report, (size_t)w->len);
    CFRunLoopStop(CFRunLoopGetCurrent());
}

// Sends a query and waits for the report that starts with the same four
// bytes. The answer's value is the last byte of its payload: byte 7 holds
// the payload length and the payload starts at byte 8.
static int hidQueryAt(const uint8_t *query, size_t n, uint8_t *value, bool first) {
    Hid h;
    int rc = hidOpen(&h);
    if (rc != PIXY_OK) return rc;
    HidWait w = {0};
    memcpy(w.want, query, 4);
    uint8_t buf[64];
    IOHIDDeviceRegisterInputReportCallback(h.dev, buf, sizeof(buf), hidInput, &w);
    IOHIDDeviceScheduleWithRunLoop(h.dev, CFRunLoopGetCurrent(), kCFRunLoopDefaultMode);
    rc = hidSend(&h, query, n);
    if (rc == PIXY_OK) {
        CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.7, false);
        if (!w.got) {
            rc = PIXY_ERR_TIMEOUT;
        } else {
            CFIndex at = first ? 8 : 8 + (w.data[7] ? w.data[7] - 1 : 0);
            if (at >= w.len) {
                rc = PIXY_ERR_IO;
            } else {
                *value = w.data[at];
            }
        }
    }
    IOHIDDeviceRegisterInputReportCallback(h.dev, buf, sizeof(buf), NULL, NULL);
    IOHIDDeviceUnscheduleFromRunLoop(h.dev, CFRunLoopGetCurrent(), kCFRunLoopDefaultMode);
    hidClose(&h);
    return rc;
}

// Upstream's verified sequence: 9-byte config, 200 ms pause, 4-byte commit.
static int hidConfig(uint8_t iface, uint8_t value) {
    Hid h;
    int rc = hidOpen(&h);
    if (rc != PIXY_OK) return rc;
    const uint8_t config[9] = {0x09, iface, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, value};
    const uint8_t commit[4] = {0x09, iface, 0x01, iface};
    rc = hidSend(&h, config, sizeof(config));
    if (rc == PIXY_OK) {
        usleep(200000);
        rc = hidSend(&h, commit, sizeof(commit));
    }
    hidClose(&h);
    return rc;
}

static int hidQuery(const uint8_t *query, size_t n, uint8_t *value) { return hidQueryAt(query, n, value, false); }

int pixy_mode_get(uint8_t *mode) {
    const uint8_t query[4] = {0x09, 0x01, 0x01, 0x01};
    return hidQuery(query, sizeof(query), mode);
}

int pixy_mode_set(uint8_t mode) {
    if (mode > 2) return PIXY_ERR_ARG;
    return hidConfig(0x01, mode);
}

// One-byte settings on device 4 with a plain get and set head.
static bool simpleFeature(int feature, uint8_t *get, uint8_t *set) {
    switch (feature) {
    case PIXY_FEAT_FOCUS_LOCK: *get = 0x0e; *set = 0x0d; return true;
    case PIXY_FEAT_EXPOSURE_LOCK: *get = 0x0c; *set = 0x0b; return true;
    case PIXY_FEAT_WHITE_LOCK: *get = 0x0a; *set = 0x09; return true;
    case PIXY_FEAT_OSD: *get = 0x06; *set = 0x05; return true;
    }
    return false;
}

// The gesture type a feature stands for, or -1.
static int gestureType(int feature) {
    switch (feature) {
    case PIXY_FEAT_GESTURE_0: return 0;
    case PIXY_FEAT_GESTURE_1: return 1;
    case PIXY_FEAT_GESTURE: return 2;
    case PIXY_FEAT_GESTURE_3: return 3;
    }
    return -1;
}

int pixy_feature_get(int feature, uint8_t *value) {
    uint8_t g, st;
    if (gestureType(feature) >= 0) {
        const uint8_t query[9] = {0x09, 0x04, 0x02, 0x01, 0x00, 0x01, 0x00, 0x01, (uint8_t)gestureType(feature)};
        return hidQuery(query, sizeof(query), value);
    }
    if (feature == PIXY_FEAT_AUDIO) {
        const uint8_t query[4] = {0x09, 0x05, 0x00, 0x04};
        return hidQuery(query, sizeof(query), value);
    }
    if (simpleFeature(feature, &g, &st)) {
        const uint8_t query[4] = {0x09, 0x04, 0x00, g};
        return hidQuery(query, sizeof(query), value);
    }
    if (feature == PIXY_FEAT_TRACK_TARGET) {
        // The answer is the target kind, then the live target box.
        const uint8_t query[4] = {0x09, 0x04, 0x01, 0x01};
        return hidQueryAt(query, sizeof(query), value, true);
    }
    return PIXY_ERR_ARG;
}

// A set command of the camera's newer framing: the 4-byte head, then
// 00 <n> 00 <n>, then n payload bytes. Found on real hardware (verification
// session 18): the heads upstream documents for these two settings do
// nothing on the tested camera, the ones below change the setting.
static int hidSetV2(const uint8_t head[4], const uint8_t *payload, uint8_t n) {
    Hid h;
    int rc = hidOpen(&h);
    if (rc != PIXY_OK) return rc;
    uint8_t report[24] = {head[0], head[1], head[2], head[3], 0x00, n, 0x00, n};
    if (n > 16) n = 16;
    memcpy(report + 8, payload, n);
    rc = hidSend(&h, report, (size_t)8 + n);
    hidClose(&h);
    return rc;
}

int pixy_feature_set(int feature, uint8_t value) {
    uint8_t g, st;
    if (gestureType(feature) >= 0 && value <= 1) {
        const uint8_t head[4] = {0x09, 0x04, 0x02, 0x00};
        const uint8_t payload[2] = {(uint8_t)gestureType(feature), value};
        return hidSetV2(head, payload, 2);
    }
    if (feature == PIXY_FEAT_AUDIO && value >= 1 && value <= 3) {
        const uint8_t head[4] = {0x09, 0x05, 0x00, 0x03};
        return hidSetV2(head, &value, 1);
    }
    if (simpleFeature(feature, &g, &st) && value <= 1) {
        const uint8_t head[4] = {0x09, 0x04, 0x00, st};
        return hidSetV2(head, &value, 1);
    }
    if (feature == PIXY_FEAT_TRACK_TARGET && value >= 1 && value <= 2) {
        // The kind, then three numbers sent as zero, as tested.
        const uint8_t head[4] = {0x09, 0x04, 0x01, 0x00};
        const uint8_t payload[13] = {value};
        return hidSetV2(head, payload, 13);
    }
    return PIXY_ERR_ARG;
}

// ------------------------------------------------------------------ CoreMediaIO

static bool cmioIsPixy(CMIOObjectID obj) {
    CMIOObjectPropertyAddress a = {kCMIODevicePropertyModelUID, kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
    CFStringRef s = NULL;
    UInt32 used = 0;
    if (CMIOObjectGetPropertyData(obj, &a, 0, NULL, sizeof(s), &used, &s) != noErr || !s) return false;
    NSString *model = CFBridgingRelease(s);
    // The system UVC driver's model UID ends in "VendorID_<dec> ProductID_<dec>".
    if (![model containsString:[NSString stringWithFormat:@"VendorID_%d", kVendor]]) return false;
    for (int i = 0; i < kProductCount; i++) {
        if ([model hasSuffix:[NSString stringWithFormat:@"ProductID_%d", kProducts[i]]]) return true;
    }
    return false;
}

static CMIOObjectID cmioFind(void) {
    CMIOObjectPropertyAddress a = {kCMIOHardwarePropertyDevices, kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
    UInt32 size = 0, used = 0;
    if (CMIOObjectGetPropertyDataSize(kCMIOObjectSystemObject, &a, 0, NULL, &size) != noErr || size == 0) return 0;
    CMIOObjectID ids[64];
    if (size > sizeof(ids)) size = sizeof(ids);
    if (CMIOObjectGetPropertyData(kCMIOObjectSystemObject, &a, 0, NULL, size, &used, ids) != noErr) return 0;
    for (UInt32 i = 0; i < used / sizeof(CMIOObjectID); i++) {
        if (cmioIsPixy(ids[i])) return ids[i];
    }
    return 0;
}

int pixy_camera_in_use(void) {
    CMIOObjectID cam = cmioFind();
    if (!cam) return -1;
    CMIOObjectPropertyAddress a = {kCMIODevicePropertyDeviceIsRunningSomewhere, kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
    UInt32 v = 0, used = 0;
    if (CMIOObjectGetPropertyData(cam, &a, 0, NULL, sizeof(v), &used, &v) != noErr) return -1;
    return v ? 1 : 0;
}

// ------------------------------------------------------------------ CoreAudio

static AudioObjectID audioFind(void) {
    AudioObjectPropertyAddress a = {kAudioHardwarePropertyDevices, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
    UInt32 size = 0;
    if (AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &a, 0, NULL, &size) != noErr || size == 0) return 0;
    AudioObjectID ids[128];
    if (size > sizeof(ids)) size = sizeof(ids);
    if (AudioObjectGetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, &size, ids) != noErr) return 0;
    for (UInt32 i = 0; i < size / sizeof(AudioObjectID); i++) {
        AudioObjectPropertyAddress t = {kAudioDevicePropertyTransportType, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
        UInt32 transport = 0, ts = sizeof(transport);
        if (AudioObjectGetPropertyData(ids[i], &t, 0, NULL, &ts, &transport) != noErr || transport != kAudioDeviceTransportTypeUSB) continue;
        AudioObjectPropertyAddress m = {kAudioDevicePropertyModelUID, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
        CFStringRef s = NULL;
        UInt32 ss = sizeof(s);
        if (AudioObjectGetPropertyData(ids[i], &m, 0, NULL, &ss, &s) != noErr || !s) continue;
        NSString *model = [CFBridgingRelease(s) lowercaseString];
        if ([model containsString:@"328f"]) return ids[i];
    }
    return 0;
}

void pixy_mic_state(int *present, int *in_use) {
    *present = 0;
    *in_use = 0;
    AudioObjectID mic = audioFind();
    if (!mic) return;
    AudioObjectPropertyAddress alive = {kAudioDevicePropertyDeviceIsAlive, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
    AudioObjectPropertyAddress running = {kAudioDevicePropertyDeviceIsRunningSomewhere, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
    UInt32 v = 0, size = sizeof(v);
    if (AudioObjectGetPropertyData(mic, &alive, 0, NULL, &size, &v) == noErr) *present = v ? 1 : 0;
    v = 0;
    size = sizeof(v);
    if (AudioObjectGetPropertyData(mic, &running, 0, NULL, &size, &v) == noErr) *in_use = v ? 1 : 0;
}

// ------------------------------------------------------------------ events

static dispatch_queue_t gQueue;
static CMIOObjectID gCam;
static CMIOObjectPropertyListenerBlock gCamBlock;
static AudioObjectID gMic;
static AudioObjectPropertyListenerBlock gMicBlock;
static io_connect_t gRootPort;
static bool gArmed;

static const CMIOObjectPropertyAddress kCamRunning = {kCMIODevicePropertyDeviceIsRunningSomewhere, kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
static const AudioObjectPropertyAddress kMicRunning = {kAudioDevicePropertyDeviceIsRunningSomewhere, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};

// The camera's object ID changes when it is replugged, so the per-device
// listener is moved whenever the device list changes. Runs on gQueue.
static void attachCamera(void) {
    CMIOObjectID cam = cmioFind();
    if (cam == gCam) return;
    if (gCam) CMIOObjectRemovePropertyListenerBlock(gCam, &kCamRunning, gQueue, gCamBlock);
    gCam = cam;
    if (cam) CMIOObjectAddPropertyListenerBlock(cam, &kCamRunning, gQueue, gCamBlock);
}

static void attachMic(void) {
    AudioObjectID mic = audioFind();
    if (mic == gMic) return;
    if (gMic) AudioObjectRemovePropertyListenerBlock(gMic, &kMicRunning, gQueue, gMicBlock);
    gMic = mic;
    if (mic) AudioObjectAddPropertyListenerBlock(mic, &kMicRunning, gQueue, gMicBlock);
}

static void usbChanged(void *ctx, io_iterator_t it) {
    int n = 0;
    io_object_t o;
    while ((o = IOIteratorNext(it))) { // the iterator must be drained to re-arm
        IOObjectRelease(o);
        n++;
    }
    if (n && gArmed) pixyGoEvent((int)(intptr_t)ctx);
}

static void powerChanged(void *ctx, io_service_t svc, natural_t type, void *arg) {
    switch (type) {
    case kIOMessageCanSystemSleep:
        IOAllowPowerChange(gRootPort, (long)arg);
        break;
    case kIOMessageSystemWillSleep:
        pixyGoEvent(PIXY_EV_WILL_SLEEP);
        IOAllowPowerChange(gRootPort, (long)arg);
        break;
    case kIOMessageSystemHasPoweredOn:
        pixyGoEvent(PIXY_EV_DID_WAKE);
        break;
    }
}

void pixy_start_events(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{
      gQueue = dispatch_queue_create("pixy.events", DISPATCH_QUEUE_SERIAL);

      gCamBlock = ^(UInt32 n, const CMIOObjectPropertyAddress *a) {
        pixyGoEvent(PIXY_EV_CAMERA_CHANGED);
      };
      gMicBlock = ^(UInt32 n, const AudioObjectPropertyAddress *a) {
        pixyGoEvent(PIXY_EV_AUDIO_CHANGED);
      };

      CMIOObjectPropertyAddress camList = {kCMIOHardwarePropertyDevices, kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
      CMIOObjectAddPropertyListenerBlock(kCMIOObjectSystemObject, &camList, gQueue, ^(UInt32 n, const CMIOObjectPropertyAddress *a) {
        attachCamera();
        pixyGoEvent(PIXY_EV_CAMERA_CHANGED);
      });
      AudioObjectPropertyAddress micList = {kAudioHardwarePropertyDevices, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
      AudioObjectAddPropertyListenerBlock(kAudioObjectSystemObject, &micList, gQueue, ^(UInt32 n, const AudioObjectPropertyAddress *a) {
        attachMic();
        pixyGoEvent(PIXY_EV_AUDIO_CHANGED);
      });
      dispatch_sync(gQueue, ^{
        attachCamera();
        attachMic();
      });

      // USB plug and unplug.
      IONotificationPortRef usbPort = IONotificationPortCreate(kIOMainPortDefault);
      IONotificationPortSetDispatchQueue(usbPort, gQueue);
      for (int i = 0; i < kProductCount; i++) {
        for (int pass = 0; pass < 2; pass++) {
            CFMutableDictionaryRef m = IOServiceMatching("IOUSBHostDevice");
            int v = kVendor, p = kProducts[i];
            CFNumberRef nv = CFNumberCreate(NULL, kCFNumberIntType, &v);
            CFNumberRef np = CFNumberCreate(NULL, kCFNumberIntType, &p);
            CFDictionarySetValue(m, CFSTR("idVendor"), nv);
            CFDictionarySetValue(m, CFSTR("idProduct"), np);
            CFRelease(nv);
            CFRelease(np);
            io_iterator_t it = 0;
            int kind = pass == 0 ? PIXY_EV_DEVICE_ARRIVED : PIXY_EV_DEVICE_REMOVED;
            if (IOServiceAddMatchingNotification(usbPort, pass == 0 ? kIOFirstMatchNotification : kIOTerminatedNotification, m,
                                                 usbChanged, (void *)(intptr_t)kind, &it) == KERN_SUCCESS) {
                usbChanged((void *)(intptr_t)kind, it); // drain devices already present, without an event
            }
        }
      }
      gArmed = true;

      // Screen lock and screen sleep. These only say that it happened;
      // nothing about the user or the screen's contents is read.
      NSDistributedNotificationCenter *dc = [NSDistributedNotificationCenter defaultCenter];
      [dc addObserverForName:@"com.apple.screenIsLocked" object:nil queue:nil usingBlock:^(NSNotification *n) { pixyGoEvent(PIXY_EV_AWAY); }];
      [dc addObserverForName:@"com.apple.screenIsUnlocked" object:nil queue:nil usingBlock:^(NSNotification *n) { pixyGoEvent(PIXY_EV_BACK); }];
      NSNotificationCenter *wc = [[NSWorkspace sharedWorkspace] notificationCenter];
      [wc addObserverForName:NSWorkspaceScreensDidSleepNotification object:nil queue:nil usingBlock:^(NSNotification *n) { pixyGoEvent(PIXY_EV_AWAY); }];
      [wc addObserverForName:NSWorkspaceScreensDidWakeNotification object:nil queue:nil usingBlock:^(NSNotification *n) { pixyGoEvent(PIXY_EV_BACK); }];

      // Sleep and wake.
      IONotificationPortRef powerPort = NULL;
      io_object_t notifier = 0;
      gRootPort = IORegisterForSystemPower(NULL, &powerPort, powerChanged, &notifier);
      if (gRootPort && powerPort) IONotificationPortSetDispatchQueue(powerPort, gQueue);
    });
}

// ---------------------------------------------------------------------------
// Keyboard shortcut. RegisterEventHotKey needs no Accessibility or Input
// Monitoring permission: macOS tells us about this one combination only, and
// about no other key the user types.

static EventHotKeyRef g_hotkey;
static bool g_hotkey_handler;

static OSStatus hotkey_fired(EventHandlerCallRef call, EventRef event, void *user) {
    pixyGoEvent(PIXY_EV_HOTKEY);
    return noErr;
}

static UInt32 carbon_mods(int mods) {
    UInt32 m = 0;
    if (mods & 1) m |= controlKey;
    if (mods & 2) m |= optionKey;
    if (mods & 4) m |= shiftKey;
    if (mods & 8) m |= cmdKey;
    return m;
}

int pixy_hotkey_taken(int keycode, int mods) {
    __block int taken = 0;
    void (^work)(void) = ^{
        UInt32 m = carbon_mods(mods);
        // The shortcuts of macOS itself (Spotlight, screenshots, Mission
        // Control and so on), as set in System Settings.
        CFArrayRef list = NULL;
        if (CopySymbolicHotKeys(&list) == noErr && list) {
            for (CFIndex i = 0; i < CFArrayGetCount(list); i++) {
                CFDictionaryRef d = CFArrayGetValueAtIndex(list, i);
                CFBooleanRef on = CFDictionaryGetValue(d, kHISymbolicHotKeyEnabled);
                CFNumberRef code = CFDictionaryGetValue(d, kHISymbolicHotKeyCode);
                CFNumberRef mod = CFDictionaryGetValue(d, kHISymbolicHotKeyModifiers);
                SInt32 c = -1, md = 0;
                if (!on || !CFBooleanGetValue(on) || !code || !mod) continue;
                CFNumberGetValue(code, kCFNumberSInt32Type, &c);
                CFNumberGetValue(mod, kCFNumberSInt32Type, &md);
                if (c == keycode && ((UInt32)md & (controlKey | optionKey | shiftKey | cmdKey)) == m) taken = 1;
            }
            CFRelease(list);
        }
        if (taken) return;
        // Another app that registered the same combination: macOS refuses
        // a second registration. Ours is removed again at once.
        EventHotKeyRef probe = NULL;
        EventHotKeyID hid = {'pixy', 2};
        OSStatus st = RegisterEventHotKey((UInt32)keycode, m, hid, GetEventDispatcherTarget(), kEventHotKeyExclusive, &probe);
        if (st == noErr && probe) UnregisterEventHotKey(probe);
        else taken = 2;
    };
    if ([NSThread isMainThread]) work(); else dispatch_sync(dispatch_get_main_queue(), work);
    return taken;
}

int pixy_hotkey_set(int keycode, int mods) {
    __block int rc = PIXY_OK;
    void (^work)(void) = ^{
        if (!g_hotkey_handler) {
            EventTypeSpec spec = {kEventClassKeyboard, kEventHotKeyPressed};
            InstallEventHandler(GetEventDispatcherTarget(), hotkey_fired, 1, &spec, NULL, NULL);
            g_hotkey_handler = true;
        }
        if (g_hotkey) {
            UnregisterEventHotKey(g_hotkey);
            g_hotkey = NULL;
        }
        if (keycode < 0) return;
        UInt32 m = carbon_mods(mods);
        EventHotKeyID hid = {'pixy', 1};
        if (RegisterEventHotKey((UInt32)keycode, m, hid, GetEventDispatcherTarget(), 0, &g_hotkey) != noErr) {
            g_hotkey = NULL;
            rc = PIXY_ERR_IO;
        }
    };
    if ([NSThread isMainThread]) work(); else dispatch_sync(dispatch_get_main_queue(), work);
    return rc;
}

// ---------------------------------------------------------------------------
// Menu bar icon.

@interface PixyMenuTarget : NSObject
- (void)pick:(NSMenuItem *)item;
@end
@implementation PixyMenuTarget
- (void)pick:(NSMenuItem *)item {
    pixyGoMenu((int)item.tag);
}
@end

static NSStatusItem *g_item;
static PixyMenuTarget *g_target;

void pixy_menu_set(const char *symbol, const char *tip, const char *spec) {
    NSString *sym = symbol ? [NSString stringWithUTF8String:symbol] : nil;
    NSString *tipText = tip ? [NSString stringWithUTF8String:tip] : nil;
    NSString *text = spec ? [NSString stringWithUTF8String:spec] : nil;
    dispatch_async(dispatch_get_main_queue(), ^{
        if (!text) {
            if (g_item) [[NSStatusBar systemStatusBar] removeStatusItem:g_item];
            g_item = nil;
            return;
        }
        if (!g_target) g_target = [PixyMenuTarget new];
        if (!g_item) g_item = [[NSStatusBar systemStatusBar] statusItemWithLength:NSVariableStatusItemLength];
        NSImage *img = sym ? [NSImage imageWithSystemSymbolName:sym accessibilityDescription:@"PIXY for macOS"] : nil;
        if (img) {
            img.template = YES;
            g_item.button.image = img;
            g_item.button.title = @"";
        } else {
            g_item.button.image = nil;
            g_item.button.title = @"PIXY";
        }
        g_item.button.toolTip = tipText;

        NSMenu *root = [NSMenu new];
        root.autoenablesItems = NO;
        NSMenu *into = root;
        for (NSString *line in [text componentsSeparatedByString:@"\n"]) {
            NSArray<NSString *> *f = [line componentsSeparatedByString:@"\t"];
            if (f.count < 3) continue;
            NSString *flags = f[1];
            if ([flags containsString:@"s"]) {
                [into addItem:[NSMenuItem separatorItem]];
                continue;
            }
            if ([flags containsString:@"e"]) {
                into = root;
                continue;
            }
            NSMenuItem *it = [[NSMenuItem alloc] initWithTitle:f[2] action:@selector(pick:) keyEquivalent:@""];
            it.tag = f[0].integerValue;
            it.target = g_target;
            it.enabled = ![flags containsString:@"d"];
            it.state = [flags containsString:@"c"] ? NSControlStateValueOn : NSControlStateValueOff;
            [into addItem:it];
            if ([flags containsString:@"m"]) {
                it.action = nil;
                NSMenu *sub = [NSMenu new];
                sub.autoenablesItems = NO;
                it.submenu = sub;
                into = sub;
            }
        }
        g_item.menu = root;
    });
}

void pixy_run_main(void) {
    @autoreleasepool {
        NSApplication *app = [NSApplication sharedApplication];
        // No Dock icon and no windows; only the optional menu bar icon.
        [app setActivationPolicy:NSApplicationActivationPolicyAccessory];
        [app run];
    }
}
