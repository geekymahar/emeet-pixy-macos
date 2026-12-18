# Commands this project sends to the camera

Every command the service or the test tools can send is listed here with its source. Anything not listed is not sent. There is no way to pass raw bytes from the command line, the socket or the dashboard.

## Gimbal (UVC camera terminal)

| Control | Selector | Data | Source |
|---|---|---|---|
| Pan/tilt absolute | `0x0D` | 8 bytes: pan, tilt as signed 32-bit little-endian, arc-seconds | USB Video Class 1.5, section 4.2.2.1.15 (`CT_PANTILT_ABSOLUTE_CONTROL`) |

Requests: `GET_MIN 0x82`, `GET_MAX 0x83`, `GET_CUR 0x81`, `SET_CUR 0x01`. Targets are clamped to the range the device reports.

## Picture (UVC processing unit)

The camera's VideoControl descriptor has one processing unit (ID 3 on the tested `328f:00c0`; the code reads the ID from the descriptor). The service uses five of its controls. Each is a 2-byte value.

| Control | Selector | Range reported by the tested camera | Default | Source (UVC 1.5) |
|---|---|---|---|---|
| Backlight compensation | `0x01` | 1 to 2 | 1 | 4.2.2.3.1 |
| Brightness | `0x02` | 0 to 255 | 128 | 4.2.2.3.2 |
| Contrast | `0x03` | 0 to 255 | 128 | 4.2.2.3.3 |
| Saturation | `0x07` | 0 to 255 | 128 | 4.2.2.3.8 |
| Sharpness | `0x08` | 0 to 255 | 128 | 4.2.2.3.9 |

Requests: `GET_MIN`, `GET_MAX`, `GET_DEF 0x87`, `GET_CUR`, `SET_CUR`. A control is used only if the unit's `bmControls` says it exists. Values are clamped to the reported range. The unit also advertises hue, gamma, white balance, gain and power-line frequency; the service does not touch them.

How the looks map to values is in `internal/picture/picture.go`. With every look off, each control is written back to the default the camera reports.

## Camera mode (vendor HID)

Report ID `0x09`, 32 bytes, on the HID interface with usage page `0x83`. Source: `docs/hid-protocol.md` and `hid.go` in LarsArtmann/emeet-pixyd (MIT), at the commit recorded in `docs/development/upstream-analysis.md`.

| Operation | Bytes |
|---|---|
| Set mode | `09 01 01 00 00 01 00 01 <mode>`, wait 200 ms, then `09 01 01 01` |
| Read mode | the upstream mode query |

Modes written: 0 idle, 1 tracking, 2 privacy. Mode 3 (standby) is only ever read. The serial-number query that upstream documents is not implemented anywhere in this repository.
