// C interface between the Go core and macOS frameworks.
//
// Everything here is a fixed, narrow operation. There is no function that
// takes raw HID or USB bytes from the caller, and none that reads the
// device serial number.
#ifndef PIXY_BRIDGE_H
#define PIXY_BRIDGE_H

#include <stdint.h>

enum {
    PIXY_OK = 0,
    PIXY_ERR_NOT_FOUND = 1, // no compatible camera
    PIXY_ERR_BUSY = 2,      // another app holds the HID interface exclusively
    PIXY_ERR_IO = 3,        // the transfer failed
    PIXY_ERR_TIMEOUT = 4,   // no answer from the device
    PIXY_ERR_ARG = 5,       // value outside the allowed set
};

enum {
    PIXY_EV_DEVICE_ARRIVED = 1,
    PIXY_EV_DEVICE_REMOVED = 2,
    PIXY_EV_CAMERA_CHANGED = 3,
    PIXY_EV_AUDIO_CHANGED = 4,
    PIXY_EV_WILL_SLEEP = 5,
    PIXY_EV_DID_WAKE = 6,
    PIXY_EV_HOTKEY = 7, // the user pressed the keyboard shortcut
    PIXY_EV_AWAY = 8,   // the Mac was locked or its screen went to sleep
    PIXY_EV_BACK = 9,   // unlocked, or the screen woke
};

// Pan and tilt in arc-seconds (3600 per degree), with the device's own limits.
typedef struct {
    int32_t pan, tilt;
    int32_t pan_min, pan_max;
    int32_t tilt_min, tilt_max;
} pixy_ptz;

// Is a compatible camera attached? Writes its USB product ID.
int pixy_present(int *product_id);

// Gimbal over standard UVC camera-terminal controls.
int pixy_ptz_get(pixy_ptz *out);
int pixy_ptz_set(int32_t pan, int32_t tilt); // clamped to the device limits

// Picture controls of the standard UVC processing unit. Values are the
// device's own units; the range and the factory default come from the device.
enum {
    PIXY_PIC_BRIGHTNESS = 1,
    PIXY_PIC_CONTRAST = 2,
    PIXY_PIC_SATURATION = 3,
    PIXY_PIC_SHARPNESS = 4,
    PIXY_PIC_BACKLIGHT = 5, // backlight compensation
    PIXY_PIC_ZOOM = 6,
    PIXY_PIC_FOCUS_AUTO = 7,    // 0 by hand, 1 automatic
    PIXY_PIC_FOCUS = 8,
    PIXY_PIC_EXPOSURE_AUTO = 9, // 0 by hand, 1 automatic
    PIXY_PIC_EXPOSURE = 10,     // exposure time, units of 0.1 ms
    PIXY_PIC_GAIN = 11,
    PIXY_PIC_WHITE_AUTO = 12, // 0 by hand, 1 automatic
    PIXY_PIC_WHITE = 13,      // colour temperature in kelvin
    PIXY_PIC_HUE = 14,
    PIXY_PIC_GAMMA = 15,
    PIXY_PIC_FLICKER = 16, // power line frequency: 0 off, 1 50 Hz, 2 60 Hz
    PIXY_PIC_COUNT = 17,
};
typedef struct {
    int32_t cur, min, max, def;
} pixy_range;
int pixy_picture_get(int control, pixy_range *out); // PIXY_ERR_NOT_FOUND if the camera lacks it
int pixy_picture_set(int control, int32_t value);   // clamped to the device range

// Camera mode over vendor HID: 0 idle, 1 tracking, 2 privacy (3 is read-only standby).
int pixy_mode_get(uint8_t *mode);
int pixy_mode_set(uint8_t mode); // accepts 0, 1, 2 only

// Two more settings on the same vendor HID channel.
enum {
    PIXY_FEAT_GESTURE = 1, // 0 off, 1 on
    PIXY_FEAT_AUDIO = 2,   // 1 noise cancelling, 2 live, 3 original
    // Found on real hardware, verification session 19. 0 off, 1 on unless noted.
    PIXY_FEAT_FOCUS_LOCK = 3,
    PIXY_FEAT_EXPOSURE_LOCK = 4,
    PIXY_FEAT_WHITE_LOCK = 5,
    PIXY_FEAT_OSD = 6,
    PIXY_FEAT_TRACK_TARGET = 7, // 1 face, 2 half body
    PIXY_FEAT_GESTURE_0 = 8,    // gesture types 0, 1 and 3; type 2 is PIXY_FEAT_GESTURE
    PIXY_FEAT_GESTURE_1 = 9,
    PIXY_FEAT_GESTURE_3 = 10,
};
int pixy_feature_get(int feature, uint8_t *value);
int pixy_feature_set(int feature, uint8_t value); // values outside the list above are refused

// Is any app using the physical camera? 1 yes, 0 no, -1 unknown or absent.
// Reads a CoreMediaIO property; never opens a capture session.
int pixy_camera_in_use(void);

// Microphone presence and whether some app is recording from it.
void pixy_mic_state(int *present, int *in_use);

// Start listeners. Events arrive through the Go function pixyGoEvent.
// Safe to call once.
void pixy_start_events(void);

// The keyboard shortcut. mods: 1 control, 2 option, 4 shift, 8 command.
// A negative keycode removes the shortcut. Needs pixy_run_main to be running.
int pixy_hotkey_set(int keycode, int mods);
// Reports whether a combination is taken: 0 free, 1 a macOS system shortcut
// that is switched on, 2 registered by another app. Registers nothing.
int pixy_hotkey_taken(int keycode, int mods);
// The menu bar icon. symbol is an SF Symbols name, tip the tooltip, and spec
// the menu: one line per item, "tag<TAB>flags<TAB>title". Flags: c checked,
// d disabled, s separator, m opens a submenu, e closes it. A NULL spec
// removes the icon. A chosen item is reported with pixyGoMenu(tag).
void pixy_menu_set(const char *symbol, const char *tip, const char *spec);
// Runs the main event loop on the calling (main) thread. Does not return.
void pixy_run_main(void);

#endif
