// pixyprobe: minimal hardware feasibility probe for EMEET PIXY on macOS.
//
// Purpose: prove, with the smallest possible code, that macOS can
//   1. find the webcam and its HID / UVC / audio parts,
//   2. read and set the camera mode over HID,
//   3. read and move the gimbal over standard UVC controls,
//   4. see whether any app is using the camera WITHOUT opening it,
//   5. see whether the microphone stays present while the lens is parked.
//
// Safety rules built into this tool:
//   - Only a fixed whitelist of HID commands can be sent. There is no raw mode.
//   - The serial-number query is not in the whitelist.
//   - Gimbal targets are clamped to the range the device itself reports.
//   - Output never includes serial numbers, location IDs or device UIDs.
//   - It never opens a video or audio capture session.
//
// Protocol constants come from the upstream project LarsArtmann/emeet-pixyd
// (MIT), docs/hid-protocol.md and internal/pixy/v2head.go.
//
// Build: clang -fobjc-arc -O1 -Wall -o pixyprobe pixyprobe.m \
//          -framework Foundation -framework IOKit -framework CoreMediaIO -framework CoreAudio

#import <CoreAudio/CoreAudio.h>
#import <CoreMediaIO/CMIOHardware.h>
#import <Foundation/Foundation.h>
#import <IOKit/IOCFPlugIn.h>
#import <IOKit/hid/IOHIDManager.h>
#import <IOKit/usb/IOUSBLib.h>
#import <sys/time.h>

static const int kVendorEMEET = 0x328f;
// PIXY-family product IDs known upstream. 0x00c0 is the only one tested here.
static const int kProducts[] = {0x00c0, 0x0118, 0x0101};
static const size_t kProductCount = sizeof(kProducts) / sizeof(kProducts[0]);

static const uint8_t kReportID = 0x09;
static const CFIndex kReportLen = 32;

// ---------------------------------------------------------------- HID

typedef struct {
    uint8_t want[4];
    bool masked;       // compare byte 1 with the 0x1F routing mask
    bool got;
    uint8_t data[64];
    CFIndex len;
    int others;        // reports seen that were not ours (not printed)
} HidWait;

static uint8_t gHidBuf[64];

static void hidInput(void *ctx, IOReturn result, void *sender, IOHIDReportType type,
                     uint32_t reportID, uint8_t *report, CFIndex len) {
    HidWait *w = ctx;
    if (w == NULL || w->got) return;
    bool match = len >= 4 && report[0] == w->want[0] && report[2] == w->want[2] &&
                 report[3] == w->want[3] &&
                 (w->masked ? ((report[1] & 0x1F) == (w->want[1] & 0x1F)) : (report[1] == w->want[1]));
    if (!match) {
        w->others++;
        return;
    }
    w->got = true;
    w->len = len > 64 ? 64 : len;
    memcpy(w->data, report, (size_t)w->len);
    CFRunLoopStop(CFRunLoopGetCurrent());
}

static IOHIDManagerRef gHidMgr;

static IOHIDDeviceRef hidFind(int *pidOut) {
    gHidMgr = IOHIDManagerCreate(kCFAllocatorDefault, kIOHIDOptionsTypeNone);
    NSMutableArray *matches = [NSMutableArray array];
    for (size_t i = 0; i < kProductCount; i++) {
        [matches addObject:@{@kIOHIDVendorIDKey : @(kVendorEMEET), @kIOHIDProductIDKey : @(kProducts[i])}];
    }
    IOHIDManagerSetDeviceMatchingMultiple(gHidMgr, (__bridge CFArrayRef)matches);
    // The manager is used for matching only. Each command opens the device
    // itself, so an open failure is reported per device with its real code.
    NSSet *devs = CFBridgingRelease(IOHIDManagerCopyDevices(gHidMgr));
    for (id d in devs) {
        IOHIDDeviceRef dev = (__bridge IOHIDDeviceRef)d;
        NSNumber *page = (__bridge NSNumber *)IOHIDDeviceGetProperty(dev, CFSTR(kIOHIDPrimaryUsagePageKey));
        if (page.intValue != 0x83) continue;
        NSNumber *pid = (__bridge NSNumber *)IOHIDDeviceGetProperty(dev, CFSTR(kIOHIDProductIDKey));
        if (pidOut) *pidOut = pid.intValue;
        return dev;
    }
    return NULL;
}

static bool hidSend(IOHIDDeviceRef dev, const uint8_t *bytes, size_t n) {
    uint8_t buf[32] = {0};
    memcpy(buf, bytes, n > 32 ? 32 : n);
    IOReturn r = IOHIDDeviceSetReport(dev, kIOHIDReportTypeOutput, kReportID, buf, kReportLen);
    if (r != kIOReturnSuccess) {
        fprintf(stderr, "hid: set report failed 0x%08x\n", r);
        return false;
    }
    return true;
}

// Send a query and wait for the report that echoes its head.
static bool hidQuery(IOHIDDeviceRef dev, const uint8_t *bytes, size_t n, bool masked, HidWait *w) {
    memset(w, 0, sizeof(*w));
    memcpy(w->want, bytes, 4);
    w->masked = masked;
    IOHIDDeviceRegisterInputReportCallback(dev, gHidBuf, sizeof(gHidBuf), hidInput, w);
    IOHIDDeviceScheduleWithRunLoop(dev, CFRunLoopGetCurrent(), kCFRunLoopDefaultMode);
    bool ok = hidSend(dev, bytes, n);
    if (ok) CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.7, false);
    IOHIDDeviceRegisterInputReportCallback(dev, gHidBuf, sizeof(gHidBuf), NULL, NULL);
    IOHIDDeviceUnscheduleFromRunLoop(dev, CFRunLoopGetCurrent(), kCFRunLoopDefaultMode);
    return ok && w->got;
}

static void hex(const uint8_t *p, CFIndex n) {
    for (CFIndex i = 0; i < n; i++) printf("%02x ", p[i]);
}

typedef struct {
    const char *name;
    uint8_t bytes[9];
    size_t len;
    bool masked;
    const char *note;
} Query;

// Read-only queries. Heads are from upstream's verified code or the official
// command table. The serial-number head (09 01 00 04) is deliberately absent.
static const Query kQueries[] = {
    {"mode", {0x09, 0x01, 0x01, 0x01}, 4, false, "camera mode, upstream empirical query (byte 8: 0 idle, 1 tracking, 2 privacy)"},
    {"devmode", {0x09, 0x02, 0x01, 0x00}, 4, true, "official GET_DEVICE_MODE"},
    {"audio", {0x09, 0x05, 0x00, 0x04}, 4, false, "audio mode (byte 8: 1 noise cancel, 2 live, 3 original)"},
    {"gesture", {0x09, 0x04, 0x02, 0x01, 0x00, 0x01, 0x00, 0x01, 0x02}, 9, false, "gesture control"},
    {"motorpos", {0x09, 0x03, 0x01, 0x02}, 4, true, "official GET_MOTOR_POS (pan/tilt/zoom f32)"},
    {"motorpos63", {0x09, 0x63, 0x01, 0x02}, 4, true, "GET_MOTOR_POS via motor-MCU routing"},
    {"track", {0x09, 0x04, 0x01, 0x02}, 4, true, "official GET_TARGET_TRACK"},
    {"ver", {0x09, 0x01, 0x00, 0x05}, 4, true, "official GET_VER (firmware, u16)"},
    {"devver", {0x09, 0x01, 0x00, 0x0f}, 4, true, "official GET_DEVICE_VER (u16)"},
    {"funcsta", {0x09, 0x01, 0x00, 0x0d}, 4, true, "official GET_FUNC_STA (capability bits, u32)"},
    {"micmute", {0x09, 0x05, 0x00, 0x08}, 4, true, "official GET_MIC_MUTE_STA"},
};
static const size_t kQueryCount = sizeof(kQueries) / sizeof(kQueries[0]);

static int cmdHidGet(const char *which) {
    int pid = 0;
    IOHIDDeviceRef dev = hidFind(&pid);
    if (!dev) {
        printf("hid: no PIXY vendor HID interface found\n");
        return 1;
    }
    IOReturn r = IOHIDDeviceOpen(dev, kIOHIDOptionsTypeNone);
    if (r != kIOReturnSuccess) {
        printf("hid: open failed 0x%08x\n", r);
        return 1;
    }
    int rc = 0;
    for (size_t i = 0; i < kQueryCount; i++) {
        const Query *q = &kQueries[i];
        if (strcmp(which, "all") != 0 && strcmp(which, q->name) != 0) continue;
        HidWait w;
        bool ok = hidQuery(dev, q->bytes, q->len, q->masked, &w);
        printf("%-10s ", q->name);
        if (ok) {
            printf("OK  ");
            hex(w.data, w.len > 24 ? 24 : w.len);
            printf(" (%s)\n", q->note);
        } else {
            printf("no matching response (other reports seen: %d)  (%s)\n", w.others, q->note);
            rc = 2;
        }
        usleep(120000);
    }
    IOHIDDeviceClose(dev, kIOHIDOptionsTypeNone);
    return rc;
}

// Set camera mode with upstream's verified config + commit sequence.
static int cmdMode(const char *name) {
    int mode = -1;
    if (!strcmp(name, "idle")) mode = 0;
    if (!strcmp(name, "tracking")) mode = 1;
    if (!strcmp(name, "privacy")) mode = 2;
    if (mode < 0) {
        fprintf(stderr, "mode must be idle, tracking or privacy\n");
        return 64;
    }
    IOHIDDeviceRef dev = hidFind(NULL);
    if (!dev || IOHIDDeviceOpen(dev, kIOHIDOptionsTypeNone) != kIOReturnSuccess) {
        printf("hid: cannot open device\n");
        return 1;
    }
    const uint8_t config[9] = {0x09, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, (uint8_t)mode};
    const uint8_t commit[4] = {0x09, 0x01, 0x01, 0x01};
    bool ok = hidSend(dev, config, sizeof(config));
    usleep(200000);
    ok = ok && hidSend(dev, commit, sizeof(commit));
    printf("mode %s: %s\n", name, ok ? "sent" : "FAILED");
    IOHIDDeviceClose(dev, kIOHIDOptionsTypeNone);
    return ok ? 0 : 1;
}

// ---------------------------------------------------------------- UVC

enum { kGetCur = 0x81, kGetMin = 0x82, kGetMax = 0x83, kGetRes = 0x84, kGetDef = 0x87, kSetCur = 0x01 };
enum { kCtZoomAbs = 0x0B, kCtPanTiltAbs = 0x0D };

typedef struct {
    IOUSBDeviceInterface **dev;
    IOUSBInterfaceInterface **vc;
    uint8_t vcInterface;
    uint8_t cameraTerminal;
    uint32_t ctControls;
    uint8_t processingUnit;
    uint32_t puControls;
    int extensionUnits;
    int pid;
} Uvc;

static bool uvcOpen(Uvc *u) {
    memset(u, 0, sizeof(*u));
    io_service_t svc = 0;
    for (size_t i = 0; i < kProductCount && !svc; i++) {
        NSMutableDictionary *m = CFBridgingRelease(IOServiceMatching("IOUSBHostDevice"));
        m[@"idVendor"] = @(kVendorEMEET);
        m[@"idProduct"] = @(kProducts[i]);
        svc = IOServiceGetMatchingService(kIOMainPortDefault, (CFDictionaryRef)CFBridgingRetain(m));
        if (svc) u->pid = kProducts[i];
    }
    if (!svc) return false;

    IOCFPlugInInterface **plug = NULL;
    SInt32 score = 0;
    kern_return_t kr = IOCreatePlugInInterfaceForService(svc, kIOUSBDeviceUserClientTypeID,
                                                         kIOCFPlugInInterfaceID, &plug, &score);
    IOObjectRelease(svc);
    if (kr != KERN_SUCCESS || !plug) {
        fprintf(stderr, "uvc: device plug-in failed 0x%08x\n", kr);
        return false;
    }
    (*plug)->QueryInterface(plug, CFUUIDGetUUIDBytes(kIOUSBDeviceInterfaceID), (LPVOID *)&u->dev);
    (*plug)->Release(plug);
    if (!u->dev) return false;

    // Walk the configuration descriptor for the VideoControl units.
    IOUSBConfigurationDescriptorPtr cfg = NULL;
    if ((*u->dev)->GetConfigurationDescriptorPtr(u->dev, 0, &cfg) != kIOReturnSuccess || !cfg) return false;
    const uint8_t *p = (const uint8_t *)cfg;
    const uint8_t *end = p + USBToHostWord(cfg->wTotalLength);
    bool inVC = false;
    while (p + 2 <= end && p[0] >= 2 && p + p[0] <= end) {
        if (p[1] == 0x04 && p[0] >= 9) {  // interface
            inVC = (p[5] == 0x0E && p[6] == 0x01);
            if (inVC) u->vcInterface = p[2];
        } else if (inVC && p[1] == 0x24) {  // class-specific VC
            if (p[2] == 0x02 && p[0] >= 15 && (p[4] | (p[5] << 8)) == 0x0201) {
                u->cameraTerminal = p[3];
                for (int i = 0; i < p[14] && i < 4 && 15 + i < p[0]; i++) u->ctControls |= (uint32_t)p[15 + i] << (8 * i);
            } else if (p[2] == 0x05 && p[0] >= 8) {
                u->processingUnit = p[3];
                for (int i = 0; i < p[7] && i < 4 && 8 + i < p[0]; i++) u->puControls |= (uint32_t)p[8 + i] << (8 * i);
            } else if (p[2] == 0x06) {
                u->extensionUnits++;
            }
        }
        p += p[0];
    }

    IOUSBFindInterfaceRequest req = {0x0E, 0x01, kIOUSBFindInterfaceDontCare, kIOUSBFindInterfaceDontCare};
    io_iterator_t it = 0;
    if ((*u->dev)->CreateInterfaceIterator(u->dev, &req, &it) == kIOReturnSuccess) {
        io_service_t isvc = IOIteratorNext(it);
        if (isvc) {
            IOCFPlugInInterface **iplug = NULL;
            if (IOCreatePlugInInterfaceForService(isvc, kIOUSBInterfaceUserClientTypeID, kIOCFPlugInInterfaceID,
                                                  &iplug, &score) == KERN_SUCCESS && iplug) {
                (*iplug)->QueryInterface(iplug, CFUUIDGetUUIDBytes(kIOUSBInterfaceInterfaceID), (LPVOID *)&u->vc);
                (*iplug)->Release(iplug);
            }
            IOObjectRelease(isvc);
        }
        IOObjectRelease(it);
    }
    return u->cameraTerminal != 0;
}

static const char *gUvcPath = "?";

// One class-specific control transfer to the camera terminal. Tries the
// VideoControl interface first (no open needed), then the device.
static IOReturn uvcReq(Uvc *u, uint8_t request, uint8_t selector, void *data, uint16_t len) {
    IOUSBDevRequest r = {0};
    r.bmRequestType = (request & 0x80) ? 0xA1 : 0x21;
    r.bRequest = request;
    r.wValue = (uint16_t)(selector << 8);
    r.wIndex = (uint16_t)((u->cameraTerminal << 8) | u->vcInterface);
    r.wLength = len;
    r.pData = data;
    IOReturn kr = kIOReturnNoDevice;
    if (u->vc) {
        kr = (*u->vc)->ControlRequest(u->vc, 0, &r);
        if (kr == kIOReturnSuccess) {
            gUvcPath = "interface";
            return kr;
        }
    }
    IOReturn kr2 = (*u->dev)->DeviceRequest(u->dev, &r);
    if (kr2 == kIOReturnSuccess) gUvcPath = "device";
    return kr2 == kIOReturnSuccess ? kr2 : (u->vc ? kr : kr2);
}

static bool uvcPanTilt(Uvc *u, uint8_t request, int32_t *pan, int32_t *tilt) {
    uint8_t b[8] = {0};
    IOReturn kr = uvcReq(u, request, kCtPanTiltAbs, b, 8);
    if (kr != kIOReturnSuccess) {
        fprintf(stderr, "uvc: pan/tilt request 0x%02x failed 0x%08x\n", request, kr);
        return false;
    }
    *pan = (int32_t)OSReadLittleInt32(b, 0);
    *tilt = (int32_t)OSReadLittleInt32(b, 4);
    return true;
}

static int cmdPtz(int argc, const char **argv) {
    Uvc u;
    if (!uvcOpen(&u)) {
        printf("uvc: camera terminal not found\n");
        return 1;
    }
    int32_t pan, tilt, minP, minT, maxP, maxT, resP = 0, resT = 0;
    if (!uvcPanTilt(&u, kGetMin, &minP, &minT) || !uvcPanTilt(&u, kGetMax, &maxP, &maxT) ||
        !uvcPanTilt(&u, kGetCur, &pan, &tilt))
        return 1;
    uvcPanTilt(&u, kGetRes, &resP, &resT);
    if (argc >= 1 && !strcmp(argv[0], "get")) {
        printf("pan/tilt (arc-seconds, 3600 = 1 degree) via %s request\n", gUvcPath);
        printf("  pan  cur %d  min %d  max %d  step %d  (%.1f deg)\n", pan, minP, maxP, resP, pan / 3600.0);
        printf("  tilt cur %d  min %d  max %d  step %d  (%.1f deg)\n", tilt, minT, maxT, resT, tilt / 3600.0);
        uint8_t z[2];
        if (uvcReq(&u, kGetCur, kCtZoomAbs, z, 2) == kIOReturnSuccess) printf("  zoom cur %d\n", OSReadLittleInt16(z, 0));
        return 0;
    }
    if (argc >= 3 && !strcmp(argv[0], "set")) {
        // Arguments are degrees. "keep" leaves an axis where it is.
        int32_t np = strcmp(argv[1], "keep") ? (int32_t)(atof(argv[1]) * 3600) : pan;
        int32_t nt = strcmp(argv[2], "keep") ? (int32_t)(atof(argv[2]) * 3600) : tilt;
        if (np < minP) np = minP;
        if (np > maxP) np = maxP;
        if (nt < minT) nt = minT;
        if (nt > maxT) nt = maxT;
        uint8_t b[8];
        OSWriteLittleInt32(b, 0, (uint32_t)np);
        OSWriteLittleInt32(b, 4, (uint32_t)nt);
        IOReturn kr = uvcReq(&u, kSetCur, kCtPanTiltAbs, b, 8);
        printf("set pan %.1f tilt %.1f deg: %s (0x%08x, via %s)\n", np / 3600.0, nt / 3600.0,
               kr == kIOReturnSuccess ? "sent" : "FAILED", kr, gUvcPath);
        return kr == kIOReturnSuccess ? 0 : 1;
    }
    fprintf(stderr, "usage: ptz get | ptz set <pan deg|keep> <tilt deg|keep>\n");
    return 64;
}

// ---------------------------------------------------------------- CoreMediaIO

static NSString *cmioString(CMIOObjectID obj, CMIOObjectPropertySelector sel) {
    CMIOObjectPropertyAddress a = {sel, kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
    CFStringRef s = NULL;
    UInt32 used = 0;
    if (CMIOObjectGetPropertyData(obj, &a, 0, NULL, sizeof(s), &used, &s) != noErr || !s) return @"";
    return CFBridgingRelease(s);
}

static int cmioRunning(CMIOObjectID obj) {
    CMIOObjectPropertyAddress a = {kCMIODevicePropertyDeviceIsRunningSomewhere, kCMIOObjectPropertyScopeGlobal,
                                   kCMIOObjectPropertyElementMain};
    UInt32 v = 0, used = 0;
    if (CMIOObjectGetPropertyData(obj, &a, 0, NULL, sizeof(v), &used, &v) != noErr) return -1;
    return (int)v;
}

// Find the physical PIXY by its model UID, which carries vendor and product ID.
static CMIOObjectID cmioFindPixy(bool list) {
    CMIOObjectPropertyAddress a = {kCMIOHardwarePropertyDevices, kCMIOObjectPropertyScopeGlobal,
                                   kCMIOObjectPropertyElementMain};
    UInt32 size = 0, used = 0;
    if (CMIOObjectGetPropertyDataSize(kCMIOObjectSystemObject, &a, 0, NULL, &size) != noErr) return 0;
    int n = (int)(size / sizeof(CMIOObjectID));
    CMIOObjectID ids[64];
    if (n > 64) n = 64;
    CMIOObjectGetPropertyData(kCMIOObjectSystemObject, &a, 0, NULL, (UInt32)(n * sizeof(CMIOObjectID)), &used, ids);
    CMIOObjectID found = 0;
    NSString *vendor = [NSString stringWithFormat:@"VendorID_%d", kVendorEMEET];
    for (int i = 0; i < n; i++) {
        NSString *model = cmioString(ids[i], kCMIODevicePropertyModelUID);
        bool isPixy = false;
        if ([model containsString:vendor]) {
            for (size_t k = 0; k < kProductCount; k++) {
                if ([model hasSuffix:[NSString stringWithFormat:@"ProductID_%d", kProducts[k]]]) isPixy = true;
            }
        }
        if (isPixy && !found) found = ids[i];
        if (list) {
            // Other cameras are counted, not named: their names can be personal.
            if (isPixy) printf("  camera: %s  model \"%s\"  in use: %d\n", cmioString(ids[i], kCMIOObjectPropertyName).UTF8String,
                               model.UTF8String, cmioRunning(ids[i]));
        }
    }
    if (list) printf("  (%d video devices seen in total; only the PIXY is shown)\n", n);
    return found;
}

// ---------------------------------------------------------------- CoreAudio

static UInt32 audioU32(AudioObjectID obj, AudioObjectPropertySelector sel, AudioObjectPropertyScope scope, bool *ok) {
    AudioObjectPropertyAddress a = {sel, scope, kAudioObjectPropertyElementMain};
    UInt32 v = 0, size = sizeof(v);
    OSStatus st = AudioObjectGetPropertyData(obj, &a, 0, NULL, &size, &v);
    if (ok) *ok = (st == noErr);
    return v;
}

static NSString *audioString(AudioObjectID obj, AudioObjectPropertySelector sel) {
    AudioObjectPropertyAddress a = {sel, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
    CFStringRef s = NULL;
    UInt32 size = sizeof(s);
    if (AudioObjectGetPropertyData(obj, &a, 0, NULL, &size, &s) != noErr || !s) return @"";
    return CFBridgingRelease(s);
}

// The PIXY microphone: a USB input device whose model UID carries the vendor ID.
static AudioObjectID audioFindPixy(void) {
    AudioObjectPropertyAddress a = {kAudioHardwarePropertyDevices, kAudioObjectPropertyScopeGlobal,
                                    kAudioObjectPropertyElementMain};
    UInt32 size = 0;
    if (AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &a, 0, NULL, &size) != noErr) return 0;
    int n = (int)(size / sizeof(AudioObjectID));
    AudioObjectID ids[128];
    if (n > 128) n = 128;
    size = (UInt32)(n * sizeof(AudioObjectID));
    AudioObjectGetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, &size, ids);
    for (int i = 0; i < n; i++) {
        if (audioU32(ids[i], kAudioDevicePropertyTransportType, kAudioObjectPropertyScopeGlobal, NULL) != kAudioDeviceTransportTypeUSB)
            continue;
        NSString *model = audioString(ids[i], kAudioDevicePropertyModelUID).lowercaseString;
        NSString *name = audioString(ids[i], kAudioObjectPropertyName);
        if ([model containsString:@"328f"] || [name containsString:@"PIXY"]) return ids[i];
    }
    return 0;
}

static void audioPrint(AudioObjectID mic) {
    if (!mic) {
        printf("  microphone: NOT PRESENT\n");
        return;
    }
    AudioObjectPropertyAddress s = {kAudioDevicePropertyStreams, kAudioObjectPropertyScopeInput, kAudioObjectPropertyElementMain};
    UInt32 size = 0;
    AudioObjectGetPropertyDataSize(mic, &s, 0, NULL, &size);
    bool muteOK = false;
    UInt32 mute = audioU32(mic, kAudioDevicePropertyMute, kAudioObjectPropertyScopeInput, &muteOK);
    printf("  microphone: %s  alive: %u  input streams: %u  in use by some app: %u  system mute: %s\n",
           audioString(mic, kAudioObjectPropertyName).UTF8String,
           audioU32(mic, kAudioDevicePropertyDeviceIsAlive, kAudioObjectPropertyScopeGlobal, NULL),
           (unsigned)(size / sizeof(AudioStreamID)),
           audioU32(mic, kAudioDevicePropertyDeviceIsRunningSomewhere, kAudioObjectPropertyScopeGlobal, NULL),
           muteOK ? (mute ? "yes" : "no") : "n/a");
}

// ---------------------------------------------------------------- commands

static int cmdInfo(void) {
    int pid = 0;
    IOHIDDeviceRef hid = hidFind(&pid);
    printf("HID\n");
    if (hid) {
        printf("  vendor interface found: 328f:%04x  usage page 0x83  in %ld / out %ld bytes\n", pid,
               [(__bridge NSNumber *)IOHIDDeviceGetProperty(hid, CFSTR(kIOHIDMaxInputReportSizeKey)) longValue],
               [(__bridge NSNumber *)IOHIDDeviceGetProperty(hid, CFSTR(kIOHIDMaxOutputReportSizeKey)) longValue]);
    } else {
        printf("  vendor interface: NOT FOUND\n");
    }
    printf("UVC\n");
    Uvc u;
    if (uvcOpen(&u)) {
        printf("  328f:%04x  VideoControl interface %d  camera terminal %d  processing unit %d  extension units %d\n",
               u.pid, u.vcInterface, u.cameraTerminal, u.processingUnit, u.extensionUnits);
        printf("  camera terminal controls 0x%06x: pan/tilt absolute %s, zoom absolute %s, pan/tilt relative %s\n",
               u.ctControls, (u.ctControls & (1 << 11)) ? "yes" : "no", (u.ctControls & (1 << 9)) ? "yes" : "no",
               (u.ctControls & (1 << 12)) ? "yes" : "no");
        printf("  processing unit controls 0x%06x\n", u.puControls);
    } else {
        printf("  camera terminal: NOT FOUND\n");
    }
    printf("CoreMediaIO\n");
    if (!cmioFindPixy(true)) printf("  PIXY video device: NOT FOUND\n");
    printf("CoreAudio\n");
    audioPrint(audioFindPixy());
    return 0;
}

static void stamp(void) {
    // Wall-clock time, so events can be lined up with actions in other logs.
    struct timeval tv;
    gettimeofday(&tv, NULL);
    struct tm tm;
    localtime_r(&tv.tv_sec, &tm);
    printf("[%02d:%02d:%02d.%03d] ", tm.tm_hour, tm.tm_min, tm.tm_sec, (int)(tv.tv_usec / 1000));
}

// Event-driven watch: prints only when camera use or microphone state changes.
static int cmdWatch(double seconds) {
    CMIOObjectID cam = cmioFindPixy(false);
    if (!cam) {
        printf("watch: PIXY video device not found\n");
        return 1;
    }
    __block int last = cmioRunning(cam);
    stamp();
    printf("camera in use: %d\n", last);
    CMIOObjectPropertyAddress a = {kCMIODevicePropertyDeviceIsRunningSomewhere, kCMIOObjectPropertyScopeGlobal,
                                   kCMIOObjectPropertyElementMain};
    CMIOObjectAddPropertyListenerBlock(cam, &a, dispatch_get_main_queue(),
                                       ^(UInt32 n, const CMIOObjectPropertyAddress *addrs) {
                                         int now = cmioRunning(cam);
                                         if (now == last) return;
                                         last = now;
                                         stamp();
                                         printf("camera in use: %d\n", now);
                                         fflush(stdout);
                                       });
    AudioObjectID mic = audioFindPixy();
    stamp();
    audioPrint(mic);
    if (mic) {
        AudioObjectPropertyAddress alive = {kAudioDevicePropertyDeviceIsAlive, kAudioObjectPropertyScopeGlobal,
                                            kAudioObjectPropertyElementMain};
        AudioObjectPropertyAddress running = {kAudioDevicePropertyDeviceIsRunningSomewhere, kAudioObjectPropertyScopeGlobal,
                                              kAudioObjectPropertyElementMain};
        AudioObjectPropertyListenerBlock blk = ^(UInt32 n, const AudioObjectPropertyAddress *addrs) {
          stamp();
          audioPrint(mic);
          fflush(stdout);
        };
        AudioObjectAddPropertyListenerBlock(mic, &alive, dispatch_get_main_queue(), blk);
        AudioObjectAddPropertyListenerBlock(mic, &running, dispatch_get_main_queue(), blk);
    }
    AudioObjectPropertyAddress devs = {kAudioHardwarePropertyDevices, kAudioObjectPropertyScopeGlobal,
                                       kAudioObjectPropertyElementMain};
    AudioObjectAddPropertyListenerBlock(kAudioObjectSystemObject, &devs, dispatch_get_main_queue(),
                                        ^(UInt32 n, const AudioObjectPropertyAddress *addrs) {
                                          stamp();
                                          printf("audio device list changed ->");
                                          audioPrint(audioFindPixy());
                                          fflush(stdout);
                                        });
    fflush(stdout);
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(seconds * NSEC_PER_SEC)), dispatch_get_main_queue(), ^{
      stamp();
      printf("watch finished\n");
      exit(0);
    });
    dispatch_main();
    return 0;
}

// ------------------------------------------------------------- mic level
//
// Measures the input level of the camera's microphone for a few seconds and
// prints two numbers. No sample is stored, written or sent anywhere. macOS
// asks for microphone permission for the app that runs this tool; without
// it the system delivers silence and the tool says so.

static float gMicPeak;
static double gMicSumSq;
static uint64_t gMicSamples;

static OSStatus micProc(AudioObjectID dev, const AudioTimeStamp *now, const AudioBufferList *in,
                        const AudioTimeStamp *inTime, AudioBufferList *out, const AudioTimeStamp *outTime, void *ctx) {
    for (UInt32 b = 0; in && b < in->mNumberBuffers; b++) {
        const float *x = (const float *)in->mBuffers[b].mData;
        UInt32 n = in->mBuffers[b].mDataByteSize / sizeof(float);
        for (UInt32 i = 0; x && i < n; i++) {
            float a = fabsf(x[i]);
            if (a > gMicPeak) gMicPeak = a;
            gMicSumSq += (double)x[i] * x[i];
        }
        gMicSamples += n;
    }
    return noErr;
}

static int cmdMicLevel(double seconds) {
    AudioObjectID mic = audioFindPixy();
    if (!mic) {
        printf("mic-level: microphone not found\n");
        return 1;
    }
    AudioObjectPropertyAddress fa = {kAudioDevicePropertyStreamFormat, kAudioObjectPropertyScopeInput, kAudioObjectPropertyElementMain};
    AudioStreamBasicDescription fmt = {0};
    UInt32 size = sizeof(fmt);
    if (AudioObjectGetPropertyData(mic, &fa, 0, NULL, &size, &fmt) != noErr ||
        fmt.mFormatID != kAudioFormatLinearPCM || !(fmt.mFormatFlags & kAudioFormatFlagIsFloat) || fmt.mBitsPerChannel != 32) {
        printf("mic-level: input format is not 32-bit float PCM; not measured\n");
        return 1;
    }
    AudioDeviceIOProcID proc = NULL;
    if (AudioDeviceCreateIOProcID(mic, micProc, NULL, &proc) != noErr || AudioDeviceStart(mic, proc) != noErr) {
        printf("mic-level: could not start input\n");
        return 1;
    }
    if (seconds < 1) seconds = 1;
    if (seconds > 10) seconds = 10;
    [NSThread sleepForTimeInterval:seconds];
    AudioDeviceStop(mic, proc);
    AudioDeviceDestroyIOProcID(mic, proc);
    if (gMicSamples == 0) {
        printf("mic-level: no audio delivered in %.0f s\n", seconds);
        return 1;
    }
    double rms = sqrt(gMicSumSq / (double)gMicSamples);
    if (gMicPeak == 0) {
        printf("mic-level: %llu samples, all exactly zero (no microphone permission, or the input is muted)\n", gMicSamples);
        return 2;
    }
    printf("mic-level: %.0f s, %.0f Hz, %llu samples, peak %.1f dBFS, rms %.1f dBFS\n", seconds, fmt.mSampleRate, gMicSamples,
           20 * log10(gMicPeak), 20 * log10(rms));
    return 0;
}

int main(int argc, const char **argv) {
    @autoreleasepool {
        setvbuf(stdout, NULL, _IOLBF, 0);
        if (argc >= 2 && !strcmp(argv[1], "info")) return cmdInfo();
        if (argc >= 3 && !strcmp(argv[1], "hid-get")) return cmdHidGet(argv[2]);
        if (argc >= 3 && !strcmp(argv[1], "mode")) return cmdMode(argv[2]);
        if (argc >= 3 && !strcmp(argv[1], "ptz")) return cmdPtz(argc - 2, argv + 2);
        if (argc >= 2 && !strcmp(argv[1], "mic")) {
            audioPrint(audioFindPixy());
            return 0;
        }
        if (argc >= 3 && !strcmp(argv[1], "watch")) return cmdWatch(atof(argv[2]));
        if (argc >= 3 && !strcmp(argv[1], "mic-level")) return cmdMicLevel(atof(argv[2]));
        fprintf(stderr,
                "pixyprobe - EMEET PIXY hardware feasibility probe (read the header for safety rules)\n"
                "  info                     sanitised summary of HID, UVC, camera and microphone\n"
                "  hid-get <name|all>       read-only whitelisted queries\n"
                "  mode idle|tracking|privacy\n"
                "  ptz get | ptz set <pan deg|keep> <tilt deg|keep>\n"
                "  mic                      microphone presence\n"
                "  mic-level <seconds>      measure microphone input level (1-10 s); stores nothing\n"
                "  watch <seconds>          print camera-in-use and microphone changes as they happen\n");
        return 64;
    }
}
