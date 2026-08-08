# Digirig / AIOC auto-detection — research status

**Date:** 2026-07-31
**State:** research complete, design proposed, **nothing implemented**
**Hardware validated:** none — no Digirig or AIOC was plugged into the research machine

---

## 1. Goal

Make sterna's first-run experience slick by auto-detecting the two USB interfaces most hams
actually own — **Digirig** (Mobile / Lite) and **AIOC** (All-In-One-Cable) — and using them by
default when exactly one is found. "Detecting" means three things together: the audio capture and
playback device, the serial port that keys PTT, and (on Windows only) whether the capture device's
automatic gain control is switched on and quietly ruining receive audio. It must work on Linux,
macOS and Windows, with **zero external Go modules**, and it must **write nothing to disk or to the
registry** unless the operator explicitly asked for it. The open design question is where this
lives: enriching the existing `sterna devices` subcommand, or adding a dedicated `sterna probe`.

---

## 2. Constraints reminder

- **Zero external Go modules.** `go.mod` has no `require` block and there is no `go.sum`.
  `CONTRIBUTING.md:49-52` makes this a hard rule. Shell-outs to `ioreg`, `plutil`, `powershell.exe`
  are runtime dependencies, not compile-time ones, and are acceptable.
- **No cgo anywhere in the tree, except the macOS audio backend.** Windows native calls go
  through `syscall.NewLazyDLL` — see `internal/audio/winmm_windows.go:36-59` for the existing
  pattern — and Linux does ioctls on `/dev/snd`. Neither trick exists on darwin: CoreAudio's
  HAL is userspace behind private Mach IPC, and Go has no generic C-call trampoline there. So
  `internal/audio/coreaudio_darwin.{c,h,go}` is cgo, behind `//go:build darwin && cgo`, with
  the sox backend as the `!cgo` fallback. It was added because sox cannot address an AIOC's
  input at all: two CoreAudio devices share the name "AIOC Audio" and sox matches on name.
  `make dist` builds the darwin targets natively on a Mac and everything else with
  `CGO_ENABLED=0`.
- **Cross-platform via build tags.** House pattern is `_<os>.go` + `_other.go` where the fallback
  returns an error naming the working alternative. Nine files already do this (list in §3.1).
- **Correctness over speed.** Fredrik's standing preference for sterna. Prefer marking something
  unverified over shipping a plausible guess. This applies especially to the Windows AGC work,
  where it is very easy to land a registry key that does nothing.
- **Transmitting is a licensed activity** (`CONTRIBUTING.md:54-68`). Failure paths must end
  unkeyed. Any auto-selection that results in keying a radio the operator did not explicitly
  nominate needs a deliberate decision — see §5.

---

## 3. Research findings

### 3.1 Strand A — the sterna codebase (all VERIFIED, read directly)

**Audio enumeration.** `internal/audio` is pure Go. Backends dispatch in `audio.Open`
(`internal/audio/audio.go:70-92`):

| Backend | Mechanism | File |
|---|---|---|
| `alsa` | shells out to `arecord` / `aplay` | `internal/audio/exec.go:26-43` |
| `sox` | shells out to `rec` / `play`, device via `AUDIODEV` env | `internal/audio/exec.go:45-66` |
| `winmm` | `syscall.NewLazyDLL("winmm.dll")` | `internal/audio/winmm_windows.go:36-59` |
| `wav` / `null` | file-backed / discard | `internal/audio/file.go:22`, `:76` |

**Enumeration exists on Windows only.** `audio.ListDevices()` returns `capture, playback []string, ok bool`:
- `internal/audio/devices_windows.go:7-9` — real implementation via `waveInGetNumDevs` +
  `waveInGetDevCapsW` (`winmm_windows.go:149-171`).
- `internal/audio/devices_other.go:9-11` — **returns `nil, nil, false`**. This is the gap the probe
  fills.

**A device is a bare `string` everywhere.** There is no device struct — only the `Device` interface
(`audio.go:30-41`) and `Config` (`audio.go:53-67`). There is nowhere today to carry a VID:PID, a
card index and a friendly name together. Sample rate is fixed at 48000 (`audio.go:27`).

Device-string syntax per backend:
- ALSA: passed verbatim to `-D`, e.g. `plughw:CARD=Device,DEV=0`
- sox: a name placed in `AUDIODEV`
- winmm: resolved by `pickDevice` (`internal/audio/winmm.go:19-35`) — empty → `waveMapper`
  (`0xFFFFFFFF`), a bare integer → index, anything else → **case-insensitive substring match**

> ⚠️ **`WAVEINCAPS` truncates names to 31 chars + NUL.** "Microphone (USB PnP Sound Device)"
> arrives as `Microphone (USB PnP Sound Devic`. Any matching between a PnP/WASAPI friendly name and
> a waveIn name must be prefix-based — or better, resolve to the **numeric index**, which
> `pickDevice` already accepts.

**Serial / PTT.** `internal/ptt/ptt.go:50-78` cuts the spec on `:` and dispatches to `openSerial`,
`openCM108` or `rig.Dial`.

- **Unix** (`internal/ptt/serial_unix.go`, `//go:build linux || darwin`): pure stdlib.
  `os.OpenFile(dev, O_RDWR|O_NOCTTY|O_NONBLOCK, 0)` at `:57`, then raw
  `syscall.SYS_IOCTL` with `TIOCMBIS`/`TIOCMBIC` and `TIOCM_RTS`/`TIOCM_DTR` at `:71-81`. No termios
  setup at all — it never writes bytes, only toggles lines. Modes `rts` / `dtr` / `dtr-rts` mapped
  at `:45-55`; lines dropped immediately on open at `:64`.
- **Windows** (`internal/ptt/serial_windows.go`, `//go:build windows`): `syscall.CreateFile` on
  `\\.\COMn` (`openPort`, `:153-175` — prepends `\\.\` since bare names only resolve COM1–COM9).
  Keying via `kernel32.EscapeCommFunction` (`:112-117`). **`configurePort` at `:90-109` rewrites the
  DCB with all flow control off** — see §3.4, this is already correct and load-bearing.
  Re-enumeration recovery in `Unkey` at `:209-229` closes and reopens the port when RF knocks the
  device off the bus.
- **CM108 HID** (`internal/ptt/cm108_linux.go`, Linux only): 5-byte hidraw report, GPIO3
  (`:37-40`, protocol documented `:19-36`).

> **There is no serial port enumeration anywhere in the tree.** No `ListPorts`, no `/dev/tty*` glob,
> no Windows `SERIALCOMM` registry read, no `SetupDiGetClassDevs`. The only enumeration in the whole
> PTT package is `findCM108` (`cm108_linux.go:127-161`), globbing `/sys/class/hidraw/hidraw*` and
> reading `device/uevent` for `HID_ID=<bus>:<vendor>:<product>`. **That is the closest existing
> model for what the probe needs to write.**

**No default device selection exists.** Only `audio.DefaultBackend()` (`audio.go:45-50`) which picks
a *backend* — `winmm` on Windows, `alsa` otherwise — never a device. Empty `-in`/`-out` means "let
the platform decide". `-ptt` defaults to `"none"` (`cmd/sterna/main.go:115`).

> ⚠️ **`DefaultBackend()` returns `alsa` on macOS, which cannot work.** macOS operators must pass
> `-audio sox`. Incidental bug worth fixing alongside this feature.

**The precedent to follow is `cm108:auto`** (`cm108_linux.go:51-56`, refusal at `:157-159`):

> `multiple candidate HID devices (%s); pass an explicit one to avoid keying the wrong radio`

**Flags.** Shared set is `radioFlags.register` (`cmd/sterna/main.go:110-125`), used by `run`, `tx`,
`rx`: `-audio`, `-in`, `-out`, `-ptt`, `-rig`, `-monitor`, `-rig-strict`, `-txdelay`, `-record`, `-v`.
`radioFlags.open` (`main.go:127-194`) is **the single chokepoint** where those flags become
hardware — an auto-select step belongs at `main.go:128`, before `audio.Open`.

Per-command extras: `run` adds `-mycall` (required), `-bind`, `-port`, `-listen`. `tx` adds `-text`,
`-count`, `-interval`. `ptt-test` (`main.go:429-430`) defines its **own** `-ptt` (required, errors
when empty at `:434-436`) and does not use `radioFlags`. `bench` adds `-repeats`, `-save` (**defaults
to true**), `-json`. `devices` takes **no flags**.

**Subcommand dispatch is a plain `switch` on `os.Args[1]`** (`main.go:56-94`) with a `usage` const at
`main.go:36-52`. No registry — adding a command means adding a `case` and a usage line.

**`sterna devices` today** (`main.go:303-341`): on Windows prints numbered capture/playback lists
plus two hint lines; elsewhere shells out to `arecord -l` / `aplay -l`. It prints **nothing about
serial or PTT**.

**Existing config-file pattern** — exactly one, `internal/bench/bench.go`:
- `Path()` at `:161-167` → `os.UserConfigDir()/sterna/capability.json`
- `Save()` at `:170-186` — `MkdirAll(0o755)`, `MarshalIndent`, `WriteFile(0o644)`, returns the path
  so the caller can print it. **Not atomic** (no temp-file-and-rename).
- `Load()` at `:190-204` — returns `(Capability, bool)`; **missing or malformed is silently `false`,
  never an error**. Copy this convention.
- Schema `Capability` at `:57-68`.
- **There is no "load config, merge with flags" helper.** The only consumer (`main.go:286-295`) uses
  it purely to emit a warning; it never feeds a flag default. One file per concern is the
  established shape, so a probe cache would be its own `interface.json`.

**Build-tag files** (the pattern to match): `internal/audio/{winmm_windows,winmm_other,devices_windows,devices_other}.go`,
`internal/ptt/{serial_windows,serial_unix,serial_other,cm108_linux,cm108_other}.go`.
Pure logic is deliberately kept **out** of tagged files so it is testable everywhere — see the
comment at `internal/audio/winmm.go:17-18`, and `winmm_test.go` which tests `pickDevice` on all
platforms. **Do the same for the VID:PID table and pairing rules.**

**`contrib/udev/99-sterna.rules` already contains the right IDs** — `1209:7388` (AIOC, both `hidraw`
and `tty`), `10c4:ea60` (Digirig Mobile, `tty`, with the note that its HID pin is not wired), `0d8c`
and `0c76` (`hidraw`). It also sets `ENV{ID_MM_DEVICE_IGNORE}="1"`.

> 🔴 **Hard constraint derived from that file: the probe must never open a serial port.**
> ModemManager probing a fresh tty writes bytes and keys the transmitter. Detection reads metadata
> only — sysfs, ioreg, PnP. No `os.OpenFile` on a tty during detection, ever.

`internal/ptt/cm108_linux.go:121-125` is the only VID table in Go today:

```go
var cm108Vendors = map[string]string{
	"0d8c": "C-Media (CM108/CM119 family and the fobs built on them)",
	"0c76": "SSS/JMTek clone",
	"1209": "pid.codes community devices, including the AIOC",
}
```

The comment at `:118-120` explains vendor-only matching: *"writing a GPIO report to the wrong device
is harmless."* **That reasoning does not carry over to serial PTT** — asserting RTS on the wrong port
keys someone's radio. The probe needs tighter matching than this.

Also note `internal/audio/winmm_test.go:25` already asserts `pickDevice(names, "digirig")` *fails*
against a name list, and `README.md:65` notes `pnp` matches the "USB PnP Sound Device" that
Digirig-style interfaces present. `README.md:79-95` has the interface→PTT-spec table.

`docs/README.md` lists **`HARDWARE.md`** as planned-but-unwritten — that is where the VID:PID table
and per-interface notes eventually belong.

---

### 3.2 Strand B — hardware IDs

#### AIOC — VERIFIED, and the easy case

| Fact | Value | Source |
|---|---|---|
| VID:PID | **`1209:7388`** | [firmware `usb_descriptors.h`](https://github.com/skuep/AIOC/blob/master/stm32/aioc-fw/Src/usb_descriptors.h) + [pid.codes/1209/7388](https://pid.codes/1209/7388/) |
| MCU | **STM32F302**, TinyUSB — *not* RP2040 | [AIOC README](https://github.com/skuep/AIOC) |
| Strings | mfr `AIOC`, product `All-In-One-Cable`, `AIOC Audio`, `AIOC CDC`, `AIOC HID` | firmware `usb_descriptors.h` |
| iSerial | **unique, 8 lowercase hex** = CRC32 over the STM32 96-bit factory UID | firmware `usb_descriptors.c` (`get_serial()`) |
| Corroboration | `#define AIOC_VID 0x1209` / `AIOC_PID 0x7388` | Direwolf `src/cm108.c` |

> ⚠️ **The brief said RP2040. That was wrong.** It is an STM32F302. Doesn't change the design, but
> don't repeat it in docs.

Interface layout (VERIFIED from firmware) — load-bearing for Windows `MI_nn` and macOS suffixes:

| ITF | Function |
|---|---|
| 0 | Audio Control (IAD covers 0–2, `bcdADC = 0x0200` → **UAC2**) |
| 1 | Audio Streaming OUT |
| 2 | Audio Streaming IN |
| 3 | HID — firmware comment: *"For CM108 compatibility make this interface #3"* |
| 4 | CDC control (IAD covers 4–5) |
| 5 | CDC data |
| 6 | DFU Runtime — shows in Device Manager as "AIOC DFU Runtime" with a ⚠ |

`bDeviceClass = TUSB_CLASS_MISC / MISC_PROTOCOL_IAD`, so Windows `usbccgp` groups by IAD.
**Expected** MI_00 (audio), MI_03 (HID), MI_04 (CDC/COM), MI_06 (DFU) — ⚠️ *tentative, not observed*.
Do not hardcode: macOS evidence shows the CDC data interface number **changed between firmware
versions** on the same physical unit.

> ⚠️ **VID/PID are runtime-reprogrammable** via `SETTINGS_REG_USBID` (firmware `settings.h`).
> AllStarLink users reflash AIOCs to impersonate CM108s. Detection must degrade gracefully.

`usb.ids` (2026.06.26) does **not** contain the `7388` entry, so `lsusb` shows `ID 1209:7388 Generic`.

#### Digirig — VERIFIED chips, TENTATIVE topology

Digirig Mobile is **three USB devices behind an internal hub**, not one.

| Component | VID:PID | Status |
|---|---|---|
| Microchip USB2412 2-port hub | `0424:2412` | ⚠️ **TENTATIVE.** Part number `USB2412-DZK-TR` **verified** from [official schematic rev 1.9](https://digirig.net/wp-content/uploads/digirig-mobile-1_9-schematic.pdf); the ID is the USB2412 factory default and `usb.ids` lists `0424 2412 Hub` — but **no real Digirig `lsusb` dump confirms it** |
| C-Media CM108AH (older revs) | `0d8c:013c` | ✅ **VERIFIED** — real `lsusb` line at [k0tfu](https://www.k0tfu.org/deep-dives/configuring-and-optimizing-a-digirig): `C-Media Electronics CM108 Audio Device, ID 0d8c:013c` |
| C-Media CM108B (rev 1.9+) | `0d8c:0012` | ✅ **VERIFIED** — k0tfu udev rule uses `ATTRS{idProduct}=="0012"`; [AllStarLink](https://allstarlink.github.io/adv-topics/usbinterfaces/) maps CM-108B → `0x0012` |
| Silicon Labs CP2102N | `10c4:ea60` | ✅ **VERIFIED** — real `lsusb` at k0tfu: `ID 10c4:ea60 Silicon Labs CP210x UART Bridge` |

Chips confirmed from schematics revs 1.5 / 1.8 / 1.9: `CP2102N-A02-GQFN24`, `USB2412-DZK-TR`, `CM108`.

> ⚠️ **The brief said CH340. That was wrong** — Digirig Mobile is CP2102N (Silicon Labs).
> Confirmed by both the schematic and [Digirig's own getting-started page](https://digirig.net/getting-started-with-digirig-mobile/),
> which points at the SiLabs CP210x VCP driver.

CP2102N strings are **Silabs stock, not customised**, so there is no product-string identification:
`/dev/serial/by-id/usb-Silicon_Labs_CP2102N_USB_to_UART_Bridge_Controller_<serial>-if00-port0`.

**Serial numbers — the crucial asymmetry:**

- **CP2102N: unique factory serial.** *"By default, the CP2102N uses a unique 128 bit identifier as
  the serial number."* — [CP2102N datasheet](https://www.silabs.com/documents/public/data-sheets/cp2102n-datasheet.pdf).
  ✅ VERIFIED. So the Digirig's **serial half is stably identifiable across ports and reboots**.
- **Legacy CP2102 (not Digirig, but common on cheap boards): fixed `"0001"` on every unit.**
  — [CP2102/9 datasheet](https://www.silabs.com/documents/public/data-sheets/CP2102-9.pdf). ✅ VERIFIED.
  Matters because of the macOS collision behaviour in §3.4.
- **The CM108 has no iSerial at all.** ✅ VERIFIED — [Digirig forum, "Running Multiple Digirigs"](https://forum.digirig.net/t/running-multiple-digirigs-on-raspberry-pi-4-or-400/3114),
  user with two units: *"there is absolutely nothing in the audio port USB Device Descriptor that
  would enable you to distinguish one from the other."* The CM108 supports a serial via an external
  93C46 EEPROM which Digirig does not populate.

**Digirig Lite:** C-Media CM108B only. *"Digirig Lite does NOT introduce any additional devices such
as a serial port or USB hub."* — [setup manual](https://digirig.net/digirig-lite-setup-manual/)
✅ VERIFIED. No serial port; PTT is CM108 GPIO3 or VOX. Exact PID ⚠️ **TENTATIVE** (`0d8c:0012`
inferred from "same codec as Mobile").

**Digirig Shack** (larger sibling): chipset ⚠️ **UNKNOWN**, not researched.

#### False positives

`0d8c:013c` and `10c4:ea60` are two of the most common USB IDs in existence. **A Digirig Mobile
cannot be distinguished from "random CM108 dongle + random CP210x cable" by VID:PID alone.**
Near neighbours: CM108 fobs `0d8c:000c/000d/000e/0008`, CM119A `0d8c:013a`, CM119B `0d8c:0013`,
HS100 `0d8c:013c` (**same ID as CM108AH**), SSS/JMTek clones `0c76:1605/1607/160b`,
CH340 `1a86:7523`, FTDI `0403:6001`.

**Proposed policy:** treat "Digirig" as a *confidence hint*, never a gate. Fingerprint the
**topology** — a `0424:2412` hub whose only downstream children are a `0d8c:*` and a `10c4:ea60` is
a strong Digirig Mobile signature. Combined with the CP2102N's unique serial, the practical identity
is: *"the sound card belonging to the Digirig whose CAT port is `<serial>`"*. AIOC by contrast **is**
precisely identifiable and can be auto-selected with confidence.

#### Per-OS enumeration mechanism

**Linux — no shell-out at all.** ✅ mechanism VERIFIED from systemd source; ⚠️ not exercised against
real hardware.

Walk `/sys/class/sound/card*/device` and `/sys/class/tty/*/device`, `realpath`, then climb parents
until a directory contains `idVendor`. **Group by that realpath — the shared `usb_device` directory
is the correlation key.** Read `idVendor`, `idProduct`, `serial`, `manufacturer`, `product` there,
and `/sys/class/sound/cardN/id` for the ALSA card name to build `plughw:CARD=<id>,DEV=0`.

Go **bottom-up, not top-down** — nesting depth differs by driver:
- `cdc_acm` (AIOC): `.../2-3.2:1.0/tty/ttyACM0`
- `usb-serial` (cp210x, ch341, ftdi): `.../1-1.2:1.0/ttyUSB0/tty/ttyUSB0` (extra port node)

Topology naming: devices are `<bus>-<port>[.<port>...]` (e.g. `1-1.2`), interfaces are
`<device>:<config>.<interface>` (e.g. `1-1.2:1.0`). Interfaces of one physical device are directory
**children** of the device dir.

`/dev/serial/by-id` naming comes from systemd `rules.d/60-serial.rules` + `udev-builtin-usb_id.c`:
`$env{ID_BUS}-$env{ID_SERIAL}-if$env{ID_USB_INTERFACE_NUM}[-port$attr{port_number}]`, where
`ID_SERIAL` = `vendor_model[_serial][-instance]`.
- Digirig → `usb-Silicon_Labs_CP2102N_USB_to_UART_Bridge_Controller_<serial>-if00-port0` ✅ VERIFIED (k0tfu)
- AIOC → `usb-AIOC_All-In-One-Cable_<8hex>-if04` ⚠️ **TENTATIVE** — `-if04` derived from the firmware
  interface layout, not from an observed listing. No `-port0` because `cdc_acm` is not `usb-serial`.

> ⚠️ **Trap:** `/dev/snd/by-id` for two identical Digirigs produces the **same** name
> (`usb-C-Media_Electronics_Inc._USB_Audio_Device-00`) — only one symlink survives.
> `/dev/snd/by-path/` is the only unique option, and it is port-bound.

Prior art: Direwolf's `cm108_inventory()` correlates hidraw↔sound by comparing
`udev_device_get_devnode(parentdev)`. The pure-sysfs equivalent is: same realpath'd device directory.

Permissions ✅ VERIFIED from systemd `50-udev-default.rules.in` / `70-uaccess.rules.in`:
`/sys/**` world-readable (no root); `/dev/tty{USB,ACM}*` → `dialout` (uucp on Arch);
`/dev/snd/*` → `audio` + `uaccess`; `/dev/hidraw*` → **root:root 0600 by default**, which is exactly
why `contrib/udev/99-sterna.rules` exists.

**macOS — one `ioreg` call. Skip `system_profiler` entirely.**

```bash
ioreg -a -r -c IOUSBHostDevice -l
```

`-a` emits an XML plist. **Strip `<data>…</data>` → `<string></string>` first** — mandatory, because
`plutil -convert json` errors with *"invalid object in plist for destination format"* (JSON has no
data type). In a 586 KB dump there were 75 `<data>` elements from four keys (`port`,
`UsbDeviceSignature`, `kOSBundleDextUniqueIdentifier`, `ReportDescriptor`); `<data>` never nests, so
one non-greedy replace fixes it (586 KB → 200 KB JSON, exit 0). Then `plutil -convert json -o - -`
and `encoding/json`. ✅ VERIFIED locally. `man ioreg` confirms `-a`; there is **no `-j`/JSON option**.

> ⚠️ **Do not use `ioreg -p IOUSB`** — that plane holds only `IORegistryEntry`, the XHCI controller
> and `IOUSBHostDevice`. Zero interface/driver nubs. Use the **default IOService plane**.

Keys: `idVendor`, `idProduct` (decimal ints in JSON), `locationID`, `USB Serial Number` /
`kUSBSerialNumberString` (note `iSerialNumber` is just the descriptor *index*), `USB Product Name`,
`bInterfaceNumber`, `bInterfaceClass`. Children under `IORegistryEntryChildren`.

- **Serial port:** read `IOCalloutDevice` (`/dev/cu.…`) / `IODialinDevice` off the
  `IOSerialBSDClient` node. ✅ VERIFIED locally.
- **Audio:** `AppleUSBAudioEngine` nodes expose `IOAudioEngineGlobalUniqueID`, which is
  **byte-identical to CoreAudio's `kAudioDevicePropertyDeviceUID`**. ✅ VERIFIED from `coreaudiod`
  logs on the research machine. Format:
  `AppleUSBAudioEngine:<mfr>:<product>:<iSerial or locationID hex>:<streaming itf numbers>`.
  Observed examples:
  ```
  AppleUSBAudioEngine:AIOC:All_In_One_Cable:2cb91d1a:1
  AppleUSBAudioEngine:C-Media Electronics Inc.      :USB PnP Sound Device:2113000:2,1
  ```
  Gotchas: an AIOC exposes **two** CoreAudio devices (`:1` out, `:2` in); the UID *sanitises* the
  product string (`All-In-One-Cable` → `All_In_One_Cable`); C-Media's descriptor padding spaces
  survive inside the UID; and the CoreAudio **display name** is a third string again (`AIOC Audio`).

Apple's in-box dexts cover both devices ✅ VERIFIED by direct inspection of
`/System/Library/DriverExtensions/` on macOS 15.7.4 (note: dext bundle layout is flat — `Info.plist`
at the dext root, not under `Contents/`):

| dext | matches |
|---|---|
| `AppleUSBSLCOM` | `10c4:ea60` (CP2102 **and** CP2102N), `10c4:ea70` |
| `AppleUSBFTDI` | 96 personalities, VID `0403` etc. |
| `AppleUSBCHCOM` | `1a86:7523`, `1a86:55d4` |
| `AppleUSBPLCOM` | `067b:*`, `0557:2008` |

All produce an `IOSerialBSDClient` child, so **one ioreg walk handles AIOC and Digirig identically**.

Correlation key: the shared **`IOUSBHostDevice` ancestor**. Cross-check: the AIOC's 8-hex serial
literally appears in both `/dev/cu.usbmodem2cb91d1a5` and the CoreAudio UID above.

Timings ✅ **MEASURED** on macOS 15.7.4 (`/usr/bin/time -p`, 3 runs):

| Command | Wall clock |
|---|---|
| `ioreg -a -r -c IOUSBHostDevice -l` | **0.02 s** |
| `ioreg -r -c IOSerialBSDClient -l` | 0.01 s |
| `system_profiler SPUSBDataType -json` | 0.04–0.06 s |
| `system_profiler SPAudioDataType -json` | 0.18–0.20 s |
| `system_profiler -json` (all types) | **8.19 s** ← source of the "slow" reputation |

`SPUSBDataType` is device-level only — no interfaces, no `/dev` nodes, no audio linkage — so it
**cannot do correlation** even though it is fast. `-xml` is worse (alternating plist `<key>/<string>`
that `encoding/xml` can't decode naturally), and `system_profiler -xml | plutil -convert json`
**fails outright** on a single `<date>` element.

**Windows — one PowerShell process.**

```
powershell.exe -NoProfile -NonInteractive -NoLogo -Command "..."
```

Get everything in one envelope:
1. `Get-PnpDevice -PresentOnly | Select-Object Status,Class,ClassGuid,FriendlyName,InstanceId,Service,Manufacturer,HardwareID`
2. `Get-PnpDevice -PresentOnly | Get-PnpDeviceProperty -KeyName 'DEVPKEY_Device_Parent','DEVPKEY_Device_ContainerId' | Select-Object InstanceId,KeyName,Type,Data`
   — `Get-PnpDeviceProperty` accepts pipeline `CimInstance[]`, so this is **one call for all devices**,
   not N calls. ✅ documented behaviour.
3. `PortName` for every `Class=Ports` devnode.

Then rebuild the devnode tree in Go from flat `(InstanceId, Parent, ContainerId)` pairs.

**The audio-endpoint join is documented and it is *not* the parent chain.** Microsoft, verbatim:
*"**PKEY_Device_ContainerId** — Stores the container identifier of the PnP device that implements the
audio endpoint."* So `SWD\MMDEVAPI\…` endpoint ContainerId **==** `USB\VID_…` devnode ContainerId.
✅ VERIFIED from [MS Learn — Core Audio Device Properties](https://learn.microsoft.com/en-us/windows/win32/coreaudio/device-properties).

Instance-ID shapes ✅ VERIFIED from [Standard USB Identifiers](https://learn.microsoft.com/en-us/windows-hardware/drivers/install/standard-usb-identifiers):
composite parent `USB\VID_1209&PID_7388\<instance>` (driver `usbccgp`); function children
`USB\VID_v&PID_d&MI_zz`; audio endpoints `SWD\MMDEVAPI\{0.0.1.00000000}.{guid}` for capture.

Instance-segment stability: MS docs say the instance ID *"contains serial number information, if
supported by the underlying bus, or some kind of location information"*, and the
[Windows MIDI dev blog](https://devblogs.microsoft.com/windows-music-dev/the-importance-of-including-a-unique-iserialnumber-in-your-usb-midi-devices/)
makes the USB case explicit. Since the AIOC and the CP2102N both supply an iSerial, their instance
segments are stable across ports. The Digirig's CM108 does not, so it gets a location-derived
segment that changes per port. ⚠️ The **literal grammar** (`5&xxxxxxxx&0&n`) is undocumented — treat
the segment as an opaque token.

> ⚠️ **Gotchas, all VERIFIED from docs:** `ConvertTo-Json -Depth` defaults to **2** and silently
> truncates in PS 5.1 (no warning until 7.1) — always pass `-Depth 5`. Single objects serialise as
> `{}` not `[{}]` — wrap in `@(...)`. Set `[Console]::OutputEncoding` to UTF-8 or non-ASCII device
> names mangle through a Go pipe. Use `powershell.exe` 5.1, not `pwsh` (may not be installed).
> Use `-LiteralPath` — instance IDs can contain `[`/`]`. **Avoid `Win32_SerialPort`** — USB virtual
> COM ports are frequently missing from it. **Never `wmic`** — [disabled by default in Win11 23H2/24H2
> and removed on upgrade to 25H2](https://support.microsoft.com/en-us/topic/windows-management-instrumentation-command-line-wmic-removal-from-windows-e9e83c7f-4992-477f-ba1d-96f694b8665d).
> There is **no CIM association expressing the PnP tree** — `Win32_USBControllerDevice` is a flat
> controller→device list; `DEVPKEY_Device_Parent` is the only reliable route.

Cost: PowerShell startup **~130–250 ms healthy, multi-second under AV/EDR**. Budget one invocation
per sweep; consider skipping detection entirely when all flags are explicit.

#### Composite-device identity summary

| OS | Key tying audio ↔ serial of the SAME unit |
|---|---|
| Linux | shared `usb_device` sysfs directory (realpath) |
| macOS | shared `IOUSBHostDevice` ancestor in ioreg |
| Windows | `DEVPKEY_Device_ContainerId`, plus `DEVPKEY_Device_Parent` up to the shared `USB\VID_…` parent |

Two AIOCs are cleanly separable everywhere. **Two Digirigs are not**, on the audio side — the fix is
topology pairing (pair each CM108 with the CP2102N sharing its hub parent). ⚠️ On Windows it is
**UNCONFIRMED whether the CM108 and CP2102N share a ContainerId** — they are two separate USB
devices behind an internal hub, and I would expect *separate* containers. Fallback: walk
`DEVPKEY_Device_Parent` to the internal hub and back down via `DEVPKEY_Device_Children`. **Test on
real hardware before committing.**

---

### 3.3 Strand C — Windows AGC

> 🔴 **Headline: the brief was aimed at the wrong knob.** There are two unrelated "AGC"s on Windows,
> and for a Digirig/AIOC the one that ruins FT8 audio is **not** the "Audio Enhancements" checkbox
> and **not** the `FxProperties` registry key.

#### (A) Hardware AGC in the USB Audio Class Feature Unit — ✅ this is the right target

A UAC device's Feature Unit can expose an AGC control. Windows surfaces it as a KS node of subtype
`KSNODETYPE_AGC` with property `KSPROPERTY_AUDIO_AGC`, and `mmsys.cpl` renders it as the **AGC
checkbox on the "Custom" tab** of the recording device's properties.

Every Digirig setup guide points at exactly this control:
- [Clackamas County ARES](https://clackamasares.org/windows-sound-technology-stack/): *"If you ever
  see your VU meter pegged to the right in VARA FM and adjusting the knobs or pots on your sound card
  has no effect – then almost certainly you have AGC turned on"*
- [N1SPW Win11 Digirig guide](https://n1spw.net/wp-content/uploads/2024/01/How-To_Windows-11_Digirig_Configuration_v.1.3.pdf) —
  select the Microphone belonging to "USB PnP Sound Device" → **Custom tab** → uncheck AGC
- [Masters Communications FAQ](https://masterscommunications.com/products/radio-adapter/faq/disable-agc.html)

**It has a fully documented, supported, unelevated public COM API:**
[`IAudioAutoGainControl`](https://learn.microsoft.com/en-us/windows/win32/api/devicetopology/nn-devicetopology-iaudioautogaincontrol)
(`devicetopology.h`, Vista+) with `GetEnabled` / `SetEnabled`. MS Learn, verbatim: *"The
`IAudioAutoGainControl` interface provides convenient access to the `KSPROPERTY_AUDIO_AGC` property
of a subunit that has a subtype GUID value of `KSNODETYPE_AGC`."*

Access path: `IMMDevice::Activate(IID_IDeviceTopology)` → `GetConnector(0)` →
`IConnector::GetConnectedTo` → enumerate subunits → `IPart::GetSubType() == KSNODETYPE_AGC` →
`IPart::Activate(IID_IAudioAutoGainControl)` → `GetEnabled(&b)` / `SetEnabled(FALSE, ctx)`.
([Device Topologies](https://learn.microsoft.com/en-us/windows/win32/coreaudio/device-topologies))

- **No admin required.** Nothing in the docs requires elevation.
- **No registry, no service restart.** Takes effect immediately; notifications via `IControlChangeNotify`.
- **Trivially reversible** — save the `BOOL` from `GetEnabled()` before writing.
- Documented interfaces with **stable vtables**, unlike `IPolicyConfig` — safe to hand-roll from Go
  via `syscall.SyscallN` on ole32 `CoCreateInstance` + manual vtable indexing.

#### (B) `PKEY_AudioEndpoint_Disable_SysFx` — real, but the wrong target and a minefield

✅ GUID **VERIFIED** against the SDK header itself
([`mmdeviceapi.h` 10.0.16299, lines 145–147](https://raw.githubusercontent.com/tpn/winsdk-10/master/Include/10.0.16299.0/um/mmdeviceapi.h)):

```c
DEFINE_PROPERTYKEY(PKEY_AudioEndpoint_Disable_SysFx, 0x1da5d803, 0xd492, 0x4edd,
                   0x8c,0x23,0xe0,0xc0,0xff,0xee,0x7f,0x0e, 5);
#define ENDPOINT_SYSFX_ENABLED   0x00000000
#define ENDPOINT_SYSFX_DISABLED  0x00000001
```

> ⚠️ **Corrections to the brief's assumptions:**
> - It is **HKLM, not HKCU**. Machine-wide, not per-user. No HKCU MMDevices path exists.
>   `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\MMDevices\Audio\Capture\{guid}\FxProperties`
> - It lives in **`FxProperties`**, not `Properties`.
> - **`{d04e05a6-594b-4fb6-a80d-01af5eed7d1d},5` is NOT an on/off switch** — it is
>   [`PKEY_FX_StreamEffectClsid`](https://learn.microsoft.com/en-us/windows-hardware/drivers/audio/pkey-fx-streameffectclsid),
>   a **CLSID string** naming the SFX APO. Writing garbage there breaks the endpoint. **Do not touch.**
>   Siblings: `,6` ModeEffectClsid, `,7` EndpointEffectClsid, `,1`/`,2` legacy LFX/GFX.
> - **The friendly-name PKEYs were transposed.** Verified against `functiondiscoverykeys_devpkey.h`:
>   `{a45c254e-df1c-4efd-8020-67d146a850e0},`**`14`** = `PKEY_Device_FriendlyName`
>   ("Microphone (USB PnP Sound Device)"); `,`**`2`** = `PKEY_Device_DeviceDesc` ("Microphone");
>   `PKEY_DeviceInterface_FriendlyName` is a **different GUID entirely**, `{026e516e-b814-414b-83cd-856d6fef4822},2`.
> - **`{e0a941a0-88a2-4df5-8d6b-dd20bb06e8fb}` is real but render-side and undocumented by Microsoft**
>   (`,3` Headphone Virtualization, `,4` Loudness Equalization — only [Nirsoft](https://www.nirsoft.net/utils/sound_volume_view.html) documents these).
> - ⚠️ **I found no documented per-effect FxProperties boolean for capture AGC / noise suppression /
>   echo cancellation. UNCONFIRMED that one exists.** Those are vendor-APO-specific. **Do not invent one.**

Why it is the wrong target anyway:

1. It only disables **sAPOs installed by the audio adapter's INF**. MS Learn, verbatim: *"This
   property applies only to the local-effects and global-effects APOs that were installed by the .inf
   file that installed the audio adapter."* A bare UAC device (`usbaudio.sys`/`usbaudio2.sys`, "USB
   PnP Sound Device") normally has **no vendor APO at all**, so the checkbox may be absent, greyed,
   or a no-op. ⚠️ **UNCONFIRMED** whether Windows even creates an `FxProperties` key for a driverless
   UAC capture endpoint — treat "key absent" as normal, not an error.
2. **Requires admin — and even admins cannot create the key.** Etienne Dechamps
   ([dechamps/APO](https://github.com/dechamps/APO/blob/master/README.md)), verbatim: *"The only user
   with full control of that key is `TrustedInstaller`. Even Administrators have restricted
   permissions: they can add, modify and remove registry values, but they cannot change the keys."*
   `takeown` does not work on the registry.
3. **Requires an `audiosrv` restart**, which kills every audio stream on the box. Dechamps: *"The
   relevant registry entries are consumed by the Windows Audio service (`audiosrv`). To make sure
   changes are picked up, the service usually needs to be restarted."*
4. **Windows silently re-enables it after updates** — [30+ reports, thread locked, no MS fix](https://learn.microsoft.com/en-us/answers/questions/3933617/windows-11-audio-enhancements-should-be-off-by-def).
5. **No public supported API.** [MS Q&A](https://learn.microsoft.com/en-us/answers/questions/669471/how-to-control-enable-audio-enhancements-with-code):
   the effects property store is *"officially limited to audio drivers, audio engine, and sound
   control panel"*; **no public, officially-supported API exists**.

#### Other APIs evaluated

| API | Verdict |
|---|---|
| **`IPolicyConfig` / `IPolicyConfigVista`** | ⛔ **Do not use.** Undocumented, and **published headers disagree on the vtable** — [tartakynov/audioswitch](https://github.com/tartakynov/audioswitch/blob/master/IPolicyConfig.h) omits the `bFxStore` BOOL that frgnca/AudioDeviceCmdlets and xenolightning/AudioSwitcher include. Getting that wrong from hand-rolled Go `syscall` corrupts the stack **silently**. |
| **`IAudioEffectsManager`** (Win11 22000+) | Good for **detection only**. `GetAudioEffects()` returns `{id, canSetState, state}`; AGC GUID `6f64adc0-8211-11e2-8c70-2c27d7f001fa`, NS `…adbf`, AEC `…adbe`, DeepNS `…add0` (from `ksmedia.h` / [Audio Signal Processing Modes](https://learn.microsoft.com/en-us/windows-hardware/drivers/audio/audio-signal-processing-modes)). **Two blockers:** obtained via `IAudioClient::GetService`, which fails `AUDCLNT_E_NOT_INITIALIZED` unless you open and initialise a capture stream (needs mic permission, may collide with WSJT-X); and it manages effects *for the associated stream*, so it **cannot fix WSJT-X's stream**. |
| **`AUDCLNT_STREAMOPTIONS_RAW`** | Theoretically perfect, practically a **dead end**. MS Learn is unambiguous: *"Raw capture streams must not include any time varying or adaptive processing, such as echo control, automatic gain control, or noise suppression."* But it is a flag the **capturing application** sets on **its own** stream — WSJT-X/fldigi/Direwolf use PortAudio and don't set it, and sterna cannot set it on their behalf. It also only bypasses APOs, not a hardware AGC node. Worth a docs mention for anyone writing their own capture; not the fix. |
| **`IAudioProcessingObject` / `IAudioSystemEffects3`** | Authoring DDI only — what an APO *implements*. Not callable. |
| **`IAudioSystemEffectsPropertyStore`** | Win11 CAPX; requires the restricted capability `audioDeviceConfiguration` in an app manifest, which MS says *"will trigger close scrutiny"* at Store submission. **Not viable for an unsigned Go binary.** |
| **`IPropertyStore` on `IMMDevice`** | Write is **admin-only**: *"a client that is not running as an administrator is restricted to read-only access."* Also opens `Properties`, **not** `FxProperties` — which is why `IPolicyConfig(bFxStore=TRUE)` exists at all. ⚠️ UNCONFIRMED whether an admin write there reaches `FxProperties`. |

#### Read-only detection sequence (writes nothing, no elevation)

1. `IMMDeviceEnumerator::EnumAudioEndpoints(eCapture, DEVICE_STATE_ACTIVE)`
2. `OpenPropertyStore(STGM_READ)` → `PKEY_Device_FriendlyName` (`{a45c254e-…},14`),
   `PKEY_Device_EnumeratorName`, `PKEY_AudioEndpoint_GUID` (`{1da5d803-…},4` — **this string is the
   registry subkey name**; do not parse `IMMDevice::GetId()`, MS says treat it as opaque)
3. **The important one:** `IDeviceTopology` walk → `IAudioAutoGainControl::GetEnabled`
4. Optionally read `HKLM\…\FxProperties\{1da5d803-…},5` and report **three distinct states**:
   *absent* (= effects enabled, factory default), *0* (explicitly enabled), *1* (disabled). HKLM read
   access is unrestricted.
5. Optionally check for **Microsoft Voice Clarity** via `pnputil /enum-drivers`
   (`SWC\VEN_MSFT&AUDIO_EFFECTPACK_VOICECLARITY`) — shipped to 24H2/25H2/26H1 via Windows Update,
   appears under a new "Audio Processing Objects (APOs)" node, and **does attach to USB interfaces**
   (a Focusrite Scarlett user reports `0x88890008: Sample format not supported`,
   [fab.industries](https://fab.industries/blog/article/2026/voice-clarity)). ⚠️ Whether it touches
   PortAudio FT8 capture is **UNCONFIRMED** — it is documented as applying to *Communications* mode
   streams, which PortAudio doesn't tag.

#### Recommendation

**Implement (A). Document (B). Never write (B) automatically.** If `FxProperties` is ever touched, it
must be admin-gated, explicitly consented, `reg export`-backed-up first, and must record whether the
value **existed** vs **was 0** (different states; "absent" is the factory default).

⚠️ **Not verified:** that the `MMDevices\…\FxProperties` path itself changed or is ignored on 24H2+.
The path appears unchanged; the *re-enabling after updates* behaviour is confirmed, the path is not
suspect.

---

### 3.4 Bonus findings

**Windows Digirig PTT hang — cause confirmed, and sterna already handles it.**
From the Digirig developer, [forum.digirig.net](https://forum.digirig.net/t/radio-stuck-on-transmit-for-fldigi-and-wsjtx/4209), verbatim:

> *"If the radio keys up the moment you launch the software then the issue is related to the
> configuration of the serial port where RTS signal is used for the hardware flow control."*

RTS **is** PTT on a Digirig, and a port opened with `fRtsControl = RTS_CONTROL_ENABLE` (a very common
serial-library default) asserts it at open. **`internal/ptt/serial_windows.go:90-109` already gets
this right** — `configurePort` rewrites the DCB with all flow control off.

Worth adding: there is an unavoidable race between `CreateFile` and `SetCommState`, so a brief RTS
assertion at open is possible. An immediate `EscapeCommFunction(CLRRTS)` after `SetCommState` is
cheap insurance. ⚠️ **UNCONFIRMED** whether the CP2102N VCP driver actually asserts RTS before the
first `SetCommState` in practice.

Three causes to distinguish in diagnostics (all from Digirig's own docs):
- **Keys at launch** → flow control. Fix in software / app settings (WSJT-X: Handshake = **None**, PTT = **RTS**).
- **Keys correctly then hangs at first transmit** → **RFI** disrupting the serial/USB link. Ferrites
  and common-mode chokes, not software. The re-enumeration recovery at `serial_windows.go:209-229` is
  the right response.
- **Port busy on open** → another app (rigctld / VARA / Winlink) holds it. Serial ports are
  non-sharable.

⚠️ The "Serial Enumerator" checkbox (Device Manager → Port Settings → Advanced) is an **FTDI** driver
feature. **UNCONFIRMED** that the CP210x driver exposes it — probably not the culprit here.
`serenum.sys` only attaches to legacy 16550-style ports, not USB VCP. **Don't chase it.**

**macOS `/dev/cu.*` names must never be parsed — this is a correctness requirement, not style.**
✅ VERIFIED from Apple source
([`IOSerialBSDClient.cpp`](https://github.com/apple-oss-distributions/IOSerialFamily/blob/main/IOSerialFamily.kmodproj/IOSerialBSDClient.cpp)).
`createDevNodes()` is a plain concatenation of `"/dev/cu."` + `IOTTYBaseName` + `IOTTYSuffix`
(reproduced exactly against both `IOSerialBSDClient` instances on the research machine). But
`getUniqueTTYSuffix()` first checks whether that pair is already in use, and Apple's own comment says:

> *"We have seen it before so we have to generate a new suffix / I'm going to use the unit as an
> unique index for this run of the OS."*

It then replaces the suffix wholesale with `snprintf("%d", TTY_UNIT(dev))`. **So the second adapter
with a colliding serial loses its identity entirely** — first is `/dev/cu.usbserial-0001`, second
becomes `/dev/cu.usbserial-3` or similar, non-deterministic across boots and plug order. Read
`IOCalloutDevice` from ioreg and walk up to the USB parent. That is the only sound approach.

Suffix derivation (for understanding, not for reimplementation): `AppleUSBCDCACMData::createSuffix()`
uses the iSerial when *"reasonable i.e. less than 8 bytes ascii"*, else `snprintf("%x", locationID)`
with trailing zeros stripped, plus the CDC **data interface number**. ✅ VERIFIED from
[Apple's pre-10.11 source](https://github.com/apple-oss-distributions/AppleUSBCDCDriver/blob/AppleUSBCDCDriver-4303.2.1/AppleUSBCDCACM/DataDriver/Classes/AppleUSBCDCACMData.cpp).

> ⚠️ **Version boundary: the driver changed at 10.11 El Capitan, not Big Sur.** Verified by diffing
> `.gitmodules` in Apple's `distribution-macOS` release manifests (present at `os-x-1010`, absent at
> `os-x-1011`). From 10.11 it is the closed-source `AppleUSBACM.kext` (`com.apple.driver.usb.cdc.acm`,
> v5.0.0 on 15.7.4). The modern driver **dropped the ≤8-char limit** (real evidence: 10- and 12-char
> serials producing serial-derived names) and **lengthened the location fallback** (the Arduino
> `usbmodem1411` → `usbmodem14101` rename). ⚠️ The modern algorithm is **not documented by Apple
> anywhere** — treat the digit count as empirical. **A serial containing non-alphanumeric characters
> is silently discarded** and falls back to a port-bound location name (documented case: ESP32 units
> whose factory iSerial is a colon-separated MAC).
>
> The AIOC's 8-lowercase-hex CRC32 clears both the legacy and modern rules, so its node name is
> serial-derived and **port-stable on every macOS version**. Lucky, not designed.

**macOS vendor-driver conflict — a good diagnostic to add.** If the operator installed Silicon Labs'
own VCP driver alongside Apple's `AppleUSBSLCOM`, the Digirig enumerates **twice** —
`/dev/cu.SLAB_USBtoUART` **and** `/dev/cu.usbserial-<serial>` — as conflicting, non-functional
duplicate ports. Same failure documented for CH34x with WCH's driver
([Decisive Tactics](https://www.decisivetactics.com/support/view?article=device-notes-ch34x)).
Detectable as two `IOSerialBSDClient` nodes under one `IOUSBHostDevice`. Hams hit this constantly.

**macOS permissions.**
- `ioreg` and `system_profiler` need **no TCC grant and no admin** — ✅ empirically verified twice
  (non-admin, non-TTY, no GUI session; full data including iSerial, no prompt). ⚠️ This is **negative
  evidence**: Apple's documented TCC service list contains no service for USB/IOKit/system
  information, but the `PrivacyPreferencesPolicyControl` doc page 404'd, so it is not a positive
  citation.
- **Microphone TCC required since 10.14 Mojave** ✅ VERIFIED —
  [Apple](https://developer.apple.com/documentation/bundleresources/requesting-authorization-for-media-capture-on-macos):
  *"the user must explicitly grant permission for each app to access cameras and microphones."*
  **Enumeration is unaffected** — you only hit mic TCC when actually opening an input stream, so the
  probe can run freely and the permission moment is deferred.
- **The prompt names Terminal, not sterna.** TCC's attribution chain terminates at the enclosing
  recognised app; all mic grants on the research machine are bundle IDs (`com.apple.Terminal`,
  `com.googlecode.iterm2`). Apple DTS's workaround is embedding an `Info.plist` section in the binary
  — an Xcode build setting. **Not worth fighting Go's linker for.** Just document it:
  *"First run will ask Terminal for microphone access — that's expected."*
- ⚠️ **Over ssh or from `launchd` there is no GUI session, so the prompt cannot appear and capture
  just fails.** Worth an actionable error rather than a confusing one.
- ⚠️ **Apple silicon *portable* Macs, macOS 13+:** a newly attached USB accessory needs explicit
  "Allow accessory to connect" approval before it communicates at all
  ([support.apple.com/102282](https://support.apple.com/en-us/102282)). An AIOC on a MacBook can
  silently fail to enumerate.

---

## 4. Design direction

**Leaning: Option 1 — enrich `sterna devices`, auto-select in `run`** — with one carve-out.

Both options share the same engine (`internal/probe`); the only question is what the operator types.

| | **Option 1** — enrich `devices` | **Option 2** — new `sterna probe` |
|---|---|---|
| Commands | 9 (unchanged) | 10 |
| Discoverability | High — `devices` is already the first thing people run | Needs README to point at it |
| Read-only contract | `devices` gains write-capable flags. Precedent exists (`bench -save` **defaults to true**) but it's a wart | Clean: `devices` stays pure |
| Interactivity | Awkward — `devices` output gets piped; prompts don't belong | Natural home for `[Y/n]` |
| Onboarding feel | Good | Better — *"run `sterna probe`"* is a great README first line |

**Reasoning for Option 1:** the slickness lives almost entirely in `radioFlags.open`
(`cmd/sterna/main.go:127-194`) auto-selecting when flags are absent — that is **orthogonal to the
command question and should ship either way**. Given that, Option 2 buys a friendlier transcript at
the cost of a tenth command, and sterna's aesthetic is visibly minimal (a bare `switch`, nine
commands, no subcommand registry).

**The carve-out:** prompts do **not** belong in `devices`. Make every side effect an explicit flag —
`-fix-agc`, `-restore-agc`, `-save` — with **no interactive path at all**. That satisfies "nothing to
disk unless consented" more cleanly than a `[y/N]` does, and keeps `devices` pipe-safe.

If Fredrik prefers the conversational onboarding, take Option 2 — but then `devices` must print a
one-line pointer or nobody will find it.

### Proposed module boundaries

```
internal/probe/
  probe.go          // types, VID:PID table, classification, pairing — UNTAGGED, testable everywhere
  probe_test.go     // table-driven against captured sysfs/ioreg/PowerShell fixtures
  probe_linux.go    // sysfs walk, no subprocess
  probe_darwin.go   // ioreg -a → strip <data> → plutil → encoding/json
  probe_windows.go  // one powershell.exe, JSON envelope, tree rebuild in Go
  probe_other.go    // returns nil, nil
  agc_windows.go    // IDeviceTopology → IAudioAutoGainControl via syscall
  agc_other.go      // stub
```

Follow `internal/audio/winmm.go:17-18`: **all classification logic stays in the untagged file** so
the VID:PID table, the Digirig hub fingerprint and the pairing rules are tested on every platform
from fixtures. Tagged files do nothing but produce a flat `[]rawUSBDevice`.

```go
type Kind int       // Unknown, AIOC, DigirigMobile, DigirigLite, GenericCM108
type Confidence int // Exact (AIOC iSerial), Likely (Digirig hub topology), Guess (lone CM108)

type Interface struct {
    Kind       Kind
    Model      string   // "Digirig Mobile"
    Serial     string   // unique key where one exists
    Backend    string   // "alsa" | "sox" | "winmm" — feeds -audio
    Capture    string   // in the backend's own syntax
    Playback   string
    Port       string   // /dev/ttyUSB0, /dev/cu.usbserial-…, COM7
    PTTSpec    string   // "serial:/dev/ttyUSB0:rts"
    Confidence Confidence
    Notes      []string // "hardware AGC is on", "needs -audio sox", "two serial ports — remove SiLabs driver"
}

func Detect() ([]Interface, error)
```

### Three implementation constraints

1. **Never open a serial port during detection** (§3.1, ModemManager hazard). Read metadata only.
2. **Don't cache.** A cache goes stale exactly when the operator replugs — the most common failure
   mode. Probe lazily, only when a flag is unset. Linux is free, macOS is 20 ms; on Windows accept
   130 ms–2 s and skip entirely when all flags are explicit.
3. **On Windows emit the waveIn *index*, not the name** — 31-char truncation makes name matching
   fragile, and `pickDevice` already accepts an integer.

### Suggested staging for the AGC work

The COM topology walk is ~400 lines of hand-rolled vtables. Don't do it all on day one:
- **v1** — detect the device, print the exact click-path (Recording → Properties → **Custom** tab →
  uncheck AGC). Zero COM.
- **v2** — add the `IAudioAutoGainControl::GetEnabled` read so the message is conditional.
- **v3** — add `SetEnabled(FALSE)` behind `-fix-agc`, saving prior state for `-restore-agc`.

---

## 5. Open questions / blocked on

**Needs Fredrik's decision:**

1. 🔴 **Should auto-detection ever set PTT?** Auto-selecting *audio* is harmless — a wrong sound card
   is visible and recoverable. Auto-selecting *PTT* means sterna keys a transmitter the operator
   never explicitly nominated, and `-ptt` currently defaults to `none` for exactly that reason.
   **Proposal:** auto-select PTT only when exactly one known interface is present, log a WARN naming
   the port that will be keyed, and refuse with a candidate list otherwise — mirroring
   `cm108_linux.go:157-159`. **Alternative:** require an explicit opt-in like `-ptt auto`. Fredrik's call.
2. **Option 1 vs Option 2** (§4). Leaning Option 1; Option 2 is defensible if onboarding polish
   matters more than command count.
3. **Should the probe write a config at all?** `-save` → `os.UserConfigDir()/sterna/interface.json`
   is easy, but note a plain-CP2102 device cannot be reliably re-matched after a replug (§3.2) — such
   an interface should be refused for saving rather than silently pointing at the wrong radio later.
4. **Fix `audio.DefaultBackend()` returning `alsa` on macOS** as part of this work, or separately?

**Needs real hardware (see §7):**

5. Does the Digirig's CM108 share a Windows `ContainerId` with its CP2102N? Determines whether
   pairing uses ContainerId or a Parent/Children hub walk.
6. Does the Digirig's internal hub actually enumerate as `0424:2412`? The whole Digirig topology
   fingerprint hangs on this.
7. The real `/dev/serial/by-id/` name for an AIOC (`-if04` is derived, not observed).
8. Does an `IOSerialBSDClient` actually nest under `IOUSBHostDevice` on macOS? Strongly inferred (all
   four Apple serial dexts use `IOClass=IOUserSerial`) but **not directly observed** — no USB serial
   device was attached.
9. Does the AIOC's Windows `MI_nn` numbering match the firmware interface numbers?
10. Does a bare UAC capture endpoint get an `FxProperties` key at all on Win11?
11. Does the CP2102N driver assert RTS before the first `SetCommState`?

---

## 6. Next steps for the pickup session

1. **Get answers to §5 items 1–4 from Fredrik** — item 1 (auto-PTT) gates the `run` behaviour and
   should be settled before any code.
2. **Run the §7 verification checklist** against a real Digirig and a real AIOC. Capture the raw
   output of each command into `internal/probe/testdata/` — those become the test fixtures for the
   untagged classification logic, which is the whole point of the file layout in §4.
3. **Write `internal/probe/probe.go` first** — types, VID:PID table, classification and pairing —
   with `probe_test.go` driven purely by the captured fixtures. No OS calls yet. This is where
   correctness is cheapest to establish.
4. **Implement `probe_linux.go`** (easiest, no subprocess, most testable) and wire it into
   `sterna devices` as a read-only extra section. Ship that alone if it looks good.
5. **Implement `probe_darwin.go`** — ioreg + `<data>` strip + plutil. Also fix
   `audio.DefaultBackend()` for macOS while there.
6. **Implement `probe_windows.go`** — one PowerShell envelope. Validate `-Depth 5` and the UTF-8
   console encoding against a real device name with non-ASCII characters.
7. **Auto-selection in `radioFlags.open`** (`cmd/sterna/main.go:128`), per the decision from item 1.
8. **Windows AGC v1** — detection + click-path text only, no COM.
9. **Windows AGC v2/v3** — `IAudioAutoGainControl` read, then `-fix-agc` write.
10. **Write `docs/HARDWARE.md`** — already listed as planned in `docs/README.md`. The VID:PID table
    and per-interface notes belong there, not in this status file.

---

## 7. Verification checklist — when a Digirig or AIOC is plugged in

Capture **raw output** of everything below into `internal/probe/testdata/`. Run each with the device
plugged and again unplugged, so the diff is unambiguous.

### Linux

```bash
lsusb -t
lsusb -v 2>/dev/null | grep -A4 -E '1209:7388|10c4:ea60|0d8c:|0424:2412'
ls -l /dev/serial/by-id/ /dev/snd/by-id/ /dev/snd/by-path/
for d in /sys/bus/usb/devices/*/; do printf '%s %s:%s %s\n' "$d" "$(cat $d/idVendor 2>/dev/null)" "$(cat $d/idProduct 2>/dev/null)" "$(cat $d/serial 2>/dev/null)"; done
for c in /sys/class/sound/card*; do echo "$c -> $(readlink -f $c/device)"; done
for t in /sys/class/tty/ttyUSB* /sys/class/tty/ttyACM*; do echo "$t -> $(readlink -f $t/device)"; done
udevadm info -a -n /dev/ttyUSB0 | head -40
arecord -l && aplay -l
```

**Check:** does the Digirig hub show `0424:2412`? Do the CM108 and CP2102N share a parent hub
directory? Does the AIOC's by-id name end `-if04`? Does climbing from `/sys/class/sound/cardN/device`
reach the same realpath as climbing from `/sys/class/tty/ttyACM0/device`?

### macOS

```bash
ioreg -a -r -c IOUSBHostDevice -l > usbhost.plist
ioreg -a -r -c IOSerialBSDClient -l -t > serial.plist
ioreg -a -r -c AppleUSBAudioEngine -l > audio.plist
python3 -c "import re,sys; s=open('usbhost.plist').read(); open('usbhost.clean.plist','w').write(re.sub(r'<data>.*?</data>','<string></string>',s,flags=re.S))"
plutil -convert json -o - usbhost.clean.plist | python3 -m json.tool | head -100
ls -l /dev/cu.* /dev/tty.usb*
system_profiler SPUSBDataType -json | python3 -m json.tool
```

**Check:** is there an `IOSerialBSDClient` nested under the `IOUSBHostDevice` (open question §5.8)?
Does `IOCalloutDevice` match what's in `/dev/`? Does `IOAudioEngineGlobalUniqueID` contain the AIOC's
8-hex serial? Are there **two** serial nodes (SiLabs driver conflict, §3.4)? Does `product_id` ever
gain a `(name)` suffix the way `vendor_id` does?

### Windows (PowerShell, no admin)

```
powershell -NoProfile -Command "Get-PnpDevice -PresentOnly | Where-Object InstanceId -match 'VID_1209|VID_10C4|VID_0D8C|VID_0424' | Format-List FriendlyName,InstanceId,Class,Service,Status"
```
```
powershell -NoProfile -Command "Get-PnpDevice -PresentOnly | Get-PnpDeviceProperty -KeyName 'DEVPKEY_Device_Parent','DEVPKEY_Device_ContainerId' | Select-Object InstanceId,KeyName,Data | ConvertTo-Json -Depth 5"
```
```
powershell -NoProfile -Command "Get-PnpDevice -Class Ports -PresentOnly | Format-List FriendlyName,InstanceId"
```
```
powershell -NoProfile -Command "Get-PnpDevice -Class AudioEndpoint -PresentOnly | Get-PnpDeviceProperty -KeyName 'DEVPKEY_Device_ContainerId' | Select-Object InstanceId,Data | ConvertTo-Json -Depth 5"
```
```
reg query "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\MMDevices\Audio\Capture" /s /f "USB PnP"
```
```
pnputil /enum-drivers | findstr /i voiceclarity
```

**Check (the key questions):** do the CM108 and CP2102N share a `ContainerId` (§5.5)? Does the audio
endpoint's ContainerId match the USB devnode's? Does the AIOC show MI_00/03/04/06? **Does an
`FxProperties` key exist under the Digirig's capture endpoint at all** (§5.10) — this is the one that
decides whether the registry path is even worth documenting.

Also worth checking on Windows: `sterna devices` output vs the PnP friendly names, to confirm the
31-char `WAVEINCAPS` truncation behaves as predicted (§3.1).

### Sanity-check the PTT path once identified

```bash
sterna ptt-test -ptt serial:/dev/ttyUSB0:rts -hold 2s
```

**Dummy load or antenna disconnected.** Confirm it keys and, more importantly, that it **unkeys**.

---

## Appendix — confidence summary

**Verified against primary sources:** AIOC VID:PID / MCU / strings / iSerial algorithm / interface
layout (firmware source); Digirig chip part numbers (official schematics); Digirig `0d8c:013c`,
`0d8c:0012`, `10c4:ea60` (real `lsusb` dumps); CP2102N and CP2102 serial-number defaults (Silabs
datasheets); `PKEY_AudioEndpoint_Disable_SysFx` GUID and `ENDPOINT_SYSFX_*` values (Windows SDK
header); `IAudioAutoGainControl` semantics (MS Learn); raw-mode exclusion of AGC (MS Learn);
`PKEY_Device_ContainerId` as the audio-endpoint bridge (MS Learn); friendly-name PKEY pids
(`functiondiscoverykeys_devpkey.h`); Digirig RTS-flow-control hang (Digirig developer, on the record);
macOS `IOSerialBSDClient` naming and collision behaviour (Apple source); CDC-ACM driver 10.11
boundary (Apple release manifests); macOS dext VID matching and shell-out timings (measured locally);
all sterna code references (read directly).

**Tentative / unconfirmed — do not build load-bearing logic on these without checking §7:**
Digirig hub `0424:2412` against real hardware; Digirig Lite exact PID; Digirig Shack chipset entirely;
AIOC `/dev/serial/by-id` name; AIOC Windows `MI_nn` numbering; `IOSerialBSDClient` nesting under
`IOUSBHostDevice`; whether the Digirig's CM108 and CP2102N share a Windows ContainerId; whether
Windows creates `FxProperties` for a driverless UAC capture endpoint; whether any per-effect capture
AGC FxProperties boolean exists at all; whether an admin `IPropertyStore` write reaches `FxProperties`;
whether the CP2102N driver asserts RTS before the first `SetCommState`; whether Voice Clarity touches
PortAudio capture streams; the literal grammar of the Windows synthetic instance segment; the modern
macOS `usbmodem` suffix algorithm; `AppleUSBSLCOM` version history (third-party source only); the
macOS TCC negative-evidence claim.

**Explicitly not researched:** Digirig Shack; non-Digirig/AIOC interfaces (SignaLink, RigBlaster,
Xggcomms, homebrew CM108 builds); anything about Linux distributions' ALSA/PulseAudio/PipeWire
interaction with device selection.
