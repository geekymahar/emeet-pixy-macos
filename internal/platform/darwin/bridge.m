// macOS implementation of bridge.h.
//
// Protocol constants (vendor and product IDs, HID report layout, mode bytes)
// come from LarsArtmann/emeet-pixyd (MIT, Copyright (c) 2026 Lars Artmann):
// docs/hid-protocol.md and hid.go. The UVC requests are the standard USB
// Video Class camera-terminal controls. Each one was checked on hardware;
// see docs/hardware/verification.md.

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

enum { kSetCur = 0x01, kGetCur = 0x81, kGetMin = 0x82, kGetMax = 0x83 };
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

int pixy_mode_get(uint8_t *mode) {
    Hid h;
    int rc = hidOpen(&h);
    if (rc != PIXY_OK) return rc;
    const uint8_t query[4] = {0x09, 0x01, 0x01, 0x01};
    HidWait w = {0};
    memcpy(w.want, query, 4);
    uint8_t buf[64];
    IOHIDDeviceRegisterInputReportCallback(h.dev, buf, sizeof(buf), hidInput, &w);
    IOHIDDeviceScheduleWithRunLoop(h.dev, CFRunLoopGetCurrent(), kCFRunLoopDefaultMode);
    rc = hidSend(&h, query, sizeof(query));
    if (rc == PIXY_OK) {
        CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.7, false);
        if (w.got) {
            *mode = w.data[8];
        } else {
            rc = PIXY_ERR_TIMEOUT;
        }
    }
    IOHIDDeviceRegisterInputReportCallback(h.dev, buf, sizeof(buf), NULL, NULL);
    IOHIDDeviceUnscheduleFromRunLoop(h.dev, CFRunLoopGetCurrent(), kCFRunLoopDefaultMode);
    hidClose(&h);
    return rc;
}

int pixy_mode_set(uint8_t mode) {
    if (mode > 2) return PIXY_ERR_ARG;
    Hid h;
    int rc = hidOpen(&h);
    if (rc != PIXY_OK) return rc;
    // Upstream's verified sequence: 9-byte config, 200 ms pause, 4-byte commit.
    const uint8_t config[9] = {0x09, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, mode};
    const uint8_t commit[4] = {0x09, 0x01, 0x01, 0x01};
    rc = hidSend(&h, config, sizeof(config));
    if (rc == PIXY_OK) {
        usleep(200000);
        rc = hidSend(&h, commit, sizeof(commit));
    }
    hidClose(&h);
    return rc;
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

      // Sleep and wake.
      IONotificationPortRef powerPort = NULL;
      io_object_t notifier = 0;
      gRootPort = IORegisterForSystemPower(NULL, &powerPort, powerChanged, &notifier);
      if (gRootPort && powerPort) IONotificationPortSetDispatchQueue(powerPort, gQueue);
    });
}
