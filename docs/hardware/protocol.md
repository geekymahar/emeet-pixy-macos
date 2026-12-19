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

Requests: `GET_MIN`, `GET_MAX`, `GET_DEF 0x87`, `GET_CUR`, `SET_CUR`. A control is used only if the unit's `bmControls` says it exists. Values are clamped to the reported range.

Eleven more standard controls were added in session 15. They are left as the camera has them unless the user sets one by hand; no look touches them.

| Control | Unit | Selector | Bytes | Range reported by the tested camera | Default | Source (UVC 1.5) |
|---|---|---|---|---|---|---|
| Zoom absolute | camera terminal | `0x0B` | 2 | 100 to 150 | 100 | 4.2.2.1.12 |
| Focus auto | camera terminal | `0x08` | 1 | off or on | on | 4.2.2.1.9 |
| Focus absolute | camera terminal | `0x06` | 2 | 0 to 1023 | 192 | 4.2.2.1.6 |
| Auto-exposure mode | camera terminal | `0x02` | 1 | by hand (1) or an automatic mode the camera lists with `GET_RES 0x84` | automatic | 4.2.2.1.2 |
| Exposure time absolute | camera terminal | `0x04` | 4 | 1 to 5000 (units of 0.1 ms) | 300 | 4.2.2.1.4 |
| Gain | processing unit | `0x04` | 2 | 0 to 100 | 0 | 4.2.2.3.5 |
| White balance temperature auto | processing unit | `0x0B` | 1 | off or on | on | 4.2.2.3.12 |
| White balance temperature | processing unit | `0x0A` | 2 | 2300 to 7500 K | 5000 | 4.2.2.3.11 |
| Hue | processing unit | `0x06` | 2 | 0 to 255 | 128 | 4.2.2.3.7 |
| Gamma | processing unit | `0x09` | 2 | 0 to 255 | 128 | 4.2.2.3.10 |
| Power line frequency | processing unit | `0x05` | 1 | 0 off, 1 50 Hz, 2 60 Hz; the tested camera reports 1 to 2 | 1 | 4.2.2.3.6 |

Setting focus, exposure, gain or white balance by hand first switches the matching automatic control off. Switching the automatic control back on releases those values. The camera's one vendor-specific extension unit is never addressed.

How the looks map to values is in `internal/picture/picture.go`. With every look off, each control is written back to the default the camera reports.

## Camera mode (vendor HID)

Report ID `0x09`, 32 bytes, on the HID interface with usage page `0x83`. Source: `docs/hid-protocol.md` and `hid.go` in LarsArtmann/emeet-pixyd (MIT), at the commit recorded in `docs/development/upstream-analysis.md`.

| Operation | Bytes |
|---|---|
| Set mode | `09 01 01 00 00 01 00 01 <mode>`, wait 200 ms, then `09 01 01 01` |
| Read mode | the upstream mode query |

Two more settings use the same report family (same upstream source, sections "Interface IDs", "Mode Bytes" and "Query Payloads"):

| Operation | Bytes |
|---|---|
| Set gesture control | `09 04 01 00 00 01 00 01 <0 off, 1 on>`, wait 200 ms, then `09 04 01 04` |
| Read gesture control | `09 04 02 01 00 01 00 01 02` |
| Set audio mode | `09 05 01 00 00 01 00 01 <1 noise cancelling, 2 live, 3 original>`, wait 200 ms, then `09 05 01 05` |
| Read audio mode | `09 05 00 04` |

On the tested camera the two set commands above are accepted and change nothing (verification tests 139 and 140). They are kept as documented upstream; the tool reads the setting back and reports a failure.

In an answer, byte 7 is the payload length and the value is the last payload byte (from byte 8). On the tested camera the audio answer carries one byte and the gesture answer two. Other values are refused before anything is sent. After a write the service reads the setting back and reports a failure if it did not change.

Modes written: 0 idle, 1 tracking, 2 privacy. Mode 3 (standby) is only ever read. The serial-number query that upstream documents is not implemented anywhere in this repository.
