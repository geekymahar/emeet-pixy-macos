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
| Set gesture control | `09 04 02 00 00 02 00 02 02 <0 off, 1 on>` (gesture type 2). Source: found on hardware, session 18. Upstream's `09 04 01 00 …` does nothing on the tested camera |
| Read gesture control | `09 04 02 01 00 01 00 01 02` |
| Set audio mode | `09 05 00 03 00 01 00 01 <1 noise cancelling, 2 live, 3 original>`. Source: found on hardware, session 18. Upstream's `09 05 01 00 …` does nothing on the tested camera |
| Read audio mode | `09 05 00 04` |

### What session 18 found about the framing

- A command is the 4-byte head, then `00 <n> 00 <n>`, then n payload bytes. The answer echoes the head; a set answers with a status as its last payload byte: `20` accepted, `40` refused.
- Upstream's table of "official" heads (`docs/hid-protocol-official-map.md`, taken from the EMEET STUDIO program) is one row out against the tested camera: the head it lists for a command belongs to the command of the row before. Checked on hardware for: mode read (`09 01 01 01`), audio read (`09 05 00 04`), audio set (`09 05 00 03`), gesture read (`09 04 02 01`), gesture set (`09 04 02 00`).
- So a head that table calls a GET can be a SET. The probe had sent eight such heads without a payload since phase 1. Four of them were answered `20`: `09 02 01 00` (by the shifted table: set auto-privacy delay), `09 05 00 02` (set microphone switch), `09 04 00 03` (set meter mode), `09 02 02 00` (set light switch). What a set without a value does is not known; an audio set without a value was refused with `40`. Afterwards the auto-privacy delay and meter mode read 0, their earlier values are not known, and the microphone still gave a signal.
- Heads that answered a read with a value (meaning not decoded): focus mode `09 04 00 02`, meter mode `09 04 00 04`, on-screen display `09 04 00 06`, picture flip `09 04 00 07`, white balance lock `09 04 00 0a`, exposure lock `09 04 00 0c`, focus lock `09 04 00 0e`, tracking target `09 04 01 01`, auto-privacy delay `09 02 01 01`. Gesture types 0 to 4 each answer; types 1, 2 and 3 were on.
- Not to be sent: anything on device 0 (reboot, power), device 1 category 0 (serial number, version writes, factory reset), devices 6 and up (network, firmware upgrade, storage).

In an answer, byte 7 is the payload length and the value is the last payload byte (from byte 8). On the tested camera the audio answer carries one byte and the gesture answer two. Other values are refused before anything is sent. After a write the service reads the setting back and reports a failure if it did not change.

Modes written: 0 idle, 1 tracking, 2 privacy. Mode 3 (standby) is only ever read. The serial-number query that upstream documents is not implemented anywhere in this repository.

### Settings found in session 19

Set heads send `00 <n> 00 <n>` and the payload; each read is the head one row below in the table. Status `20` accepted, `40` refused.

| Setting | Set | Read | Values |
|---|---|---|---|
| Focus lock | `09 04 00 0d`, 1 byte | `09 04 00 0e` | 0 off, 1 on |
| Exposure lock | `09 04 00 0b`, 1 byte | `09 04 00 0c` | 0 off, 1 on |
| White balance lock | `09 04 00 09`, 1 byte | `09 04 00 0a` | 0 off, 1 on |
| On-screen display | `09 04 00 05`, 1 byte | `09 04 00 06` | 0 off, 1 on |
| Gesture type 0, 1, 3 | `09 04 02 00`, `<type> <0\|1>` | `09 04 02 01 00 01 00 01 <type>`, value in byte 9 | types 0 to 3 accepted, 4 refused |
| Tracking target | `09 04 01 00`, `<kind>` and 12 zero bytes | `09 04 01 01`, kind in byte 8 | 1 face, 2 half body; 3 refused. Reads 0 when not tracking |

Not built: flip (`09 04 00 08` accepted, reads 0), privacy delay, focus mode, meter mode.
