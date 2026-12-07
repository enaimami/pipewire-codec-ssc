<div align="center">

# pipewire-codec-ssc

**Samsung Seamless Codec (SSC) for Linux. Stream to Galaxy Buds from PipeWire in the same codec a Galaxy phone uses.**

[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
![PipeWire 1.6](https://img.shields.io/badge/PipeWire-1.6-4E9A06.svg)
![Arch Linux](https://img.shields.io/badge/Arch%20Linux-package-1793D1.svg?logo=archlinux&logoColor=white)
![Bluetooth A2DP](https://img.shields.io/badge/Bluetooth-A2DP%20source-0082FC.svg)
![Tested: Galaxy Buds2 Pro](https://img.shields.io/badge/tested-Galaxy%20Buds2%20Pro-black.svg)

[How it works](#how-it-works) · [Install](#install) · [SSC Helper](#the-easy-way-ssc-helper) · [Usage](#usage) · [Other distributions](#other-distributions) ·
[Troubleshooting](#troubleshooting) · [FAQ](#faq) · [Credits](#credits)

</div>

---

Galaxy Buds speak **SSC**, Samsung's own Bluetooth codec. Linux has never been able to send it, so
Buds connected to a Linux PC fall back to AAC or SBC. This project adds SSC to PipeWire as a regular
Bluetooth codec. You pick it like any other codec and the Buds get the same stream a Galaxy phone sends:
**HiFi 48 kHz / 24-bit at up to 192 kbps**.

## Highlights

| | |
|---|---|
| **Native PipeWire codec** | Shows up as *"Samsung Seamless Codec (SSC)"* next to AAC and SBC in your sound settings |
| **No PipeWire rebuild** | Loads into your distribution's own PipeWire through a free codec-plugin slot |
| **Survives upgrades** | A package-manager hook recompiles the plugin for every new PipeWire version, like DKMS does for kernel modules |
| **Fails safe** | If a rebuild ever fails, the upgrade still finishes and audio falls back to AAC/SBC |
| **Samsung's behaviour** | Same mode choice, packet format and bitrate steps (192 → 128 → 88 kbps) as Samsung's own Bluetooth stack |
| **Encoder by WillyBilly06** | Uses the open-source [samsung-ssc-encoder](https://github.com/WillyBilly06/samsung-ssc-encoder), which matches Samsung's encoder bit for bit |

## Status

| | |
|---|---|
| ✅ **Works** | Arch Linux, PipeWire 1.6.12, Galaxy Buds2 Pro, HiFi 48 kHz / 24-bit, 192 kbps. Clean audio, no dropouts. |
| 🟡 **Builds, not tested on hardware** | PipeWire 1.0.5, 1.2.7 and 1.4.2 (the plugin compiles against their codec interfaces) |
| 🟡 **Not tested** | Other Galaxy Buds models, UHQ 96 kHz mode, the Debian/Ubuntu and Fedora installer and hooks |
| ❌ **Not supported** | Receiving SSC on Linux (phone → PC). This plugin only sends. |

Tried it on other hardware or another distribution? Please open an issue either way.

## How it works

```mermaid
flowchart LR
    app["Apps<br/>(music, browser, games)"] --> pw["PipeWire"]
    pw --> plugin["SSC codec plugin<br/>this project"]
    plugin -- "RTP + SSC frames" --> bluez["BlueZ<br/>A2DP / AVDTP"]
    bluez -- "Bluetooth<br/>vendor codec 0x75 / 0x0103" --> buds(("Galaxy Buds"))
```

**The codec.** SSC is an A2DP *vendor codec*: vendor ID `0x00000075` (Samsung), codec ID `0x0103`, plus one
flags byte that lists the supported modes. The plugin advertises SSC to BlueZ. When the Buds connect they
pick a mode themselves. The Buds2 Pro advertise flags `0x3C` and choose **HiFi 48 kHz / 24-bit** (`0x0C`).
Each media packet is a 12-byte RTP header followed by one SSC frame of 864 samples, with no extra
payload header. That is exactly what a Galaxy phone sends.

**Bitrate.** When the Bluetooth link gets congested, the plugin steps the bitrate down from 192 to 128 to
88 kbps and climbs back once the link recovers, using the same levels as Samsung's stack. The Buds need no
signalling, because every SSC frame carries its own bitrate code.

**The plugin slot.** PipeWire loads Bluetooth codecs from a fixed list of plugin names. One of them,
`libspa-codec-bluez5-lc3plus.so`, is for the LC3plus codec, which distributions don't build. This project
installs SSC under that file name, so your distribution's PipeWire picks it up unmodified.

### Staying alive across PipeWire upgrades

The plugin uses PipeWire's *private* Bluetooth codec interface, which can change between releases. So the
package ships **source code**, not a binary, and rebuilds it whenever PipeWire changes:

```mermaid
flowchart LR
    up["pacman / apt / dnf<br/>upgrades PipeWire"] --> hook["package-manager hook"]
    hook --> rb["rebuild script"]
    rb --> dl["download 5 private bluez5 files<br/>for that exact PipeWire version"]
    dl --> cc["compile plugin + SSC encoder"]
    cc --> inst["install atomically into<br/>…/spa-0.2/bluez5/"]
    rb -. "any error" .-> keep["keep the old plugin,<br/>print a warning, exit 0"]
```

* The public SPA headers come from your distribution's PipeWire development files. Only the five
  private files (`media-codecs.{c,h}`, `a2dp-codec-caps.h`, `bap-codec-caps.h`, `rtp.h`) are downloaded
  from PipeWire's GitLab for the installed version, and cached per version.
* Older PipeWire releases use slightly different codec interfaces. The script detects these differences
  from the downloaded header and compiles in the matching compatibility code.
* If the plugin is already built for the installed PipeWire version, the script exits right away. This
  matters for apt, whose hook runs after every package operation.
* It refuses to overwrite the plugin file if another package owns it, for example if your distribution
  ever starts shipping LC3plus.

## Install

### The easy way: SSC Helper

One command downloads the latest helper, checks its SHA-256 checksum and starts it with sudo:

```bash
curl -fsSLO https://github.com/enaimami/pipewire-codec-ssc/releases/latest/download/get-ssc-helper.sh && bash get-ssc-helper.sh
```

Or download `ssc-helper-linux-amd64` from the [latest release](https://github.com/enaimami/pipewire-codec-ssc/releases/latest)
yourself:

```bash
chmod +x ssc-helper-linux-amd64
sudo ./ssc-helper-linux-amd64
```

It is a single-file desktop app (Go + Fyne) with four tabs:

| Tab | What it does |
|---|---|
| **Status** | Checks PipeWire, the Bluetooth plugin, build dependencies, whether SSC is loaded, and conflicts. Each problem comes with a one-click fix. |
| **Install** | Installs, updates, rebuilds or removes SSC, with live output. It uses the sources next to the binary when there are any, otherwise it downloads them from GitHub. |
| **Headphones** | Switches connected headphones to SSC, or reconnects them when they have lost their music profiles. |
| **Feedback** | Builds a diagnostics report (Bluetooth addresses, user name and home paths masked) and opens a prefilled GitHub issue. |

The helper needs root to install. Commands for the audio session (PipeWire, WirePlumber, headphones)
run as the user who started `sudo`. Without a desktop, the same actions work as text commands:
`sudo ./ssc-helper-linux-amd64 --install | --rebuild | --uninstall | --install-deps | --report`.

The binary runs on x86_64 with glibc 2.35 or newer (Ubuntu 22.04, Debian 12, Fedora 36 and later, Arch).

### Arch Linux

```bash
git clone https://github.com/enaimami/pipewire-codec-ssc
cd pipewire-codec-ssc/packaging/arch
makepkg -si
```

`makepkg` fetches the SSC encoder at a pinned commit. During installation, pacman's hook builds the plugin:

```
(2/3) Rebuilding Samsung SSC Bluetooth codec plugin for PipeWire...
==> pipewire-codec-ssc: building the plugin for PipeWire 1.6.12
==> pipewire-codec-ssc: SSC plugin built for PipeWire 1.6.12: /usr/lib/spa-0.2/bluez5/libspa-codec-bluez5-lc3plus.so
```

Then reload the Bluetooth audio service:

```bash
systemctl --user restart wireplumber
```

### Other distributions

See [Other distributions](#other-distributions).

## Usage

Connect your Buds, then select the SSC profile in your desktop's sound settings
(*"High Fidelity Playback (A2DP Sink, codec Samsung Seamless Codec (SSC))"*), or from a terminal:

```bash
pactl set-card-profile bluez_card.XX_XX_XX_XX_XX_XX a2dp-sink-ssc
```

`pactl list cards short` shows the card name. WirePlumber remembers the choice per device, so the Buds
come back on SSC every time they connect.

To check what is running:

```bash
pactl list cards | grep -E "Name: bluez|Active Profile"
journalctl --user -u wireplumber -b | grep "SSC:"
```

### Modes

| Mode | Audio | Bitrates | Picked when the headphones offer |
|---|---|---|---|
| HiFi (default) | 48 kHz · 24-bit | 192 / 128 / 88 kbps | HiFi (`0x04`) |
| SSC 44.1 | 44.1 kHz · 16-bit | 192 / 128 / 88 kbps | 44.1 kHz (`0x20`) |
| SSC 48 | 48 kHz · 16-bit | 192 / 128 / 88 kbps | 48 kHz only (`0x10`) |
| UHQ | 96 kHz · 24-bit | 584 / 291 / 152 kbps | UHQ (`0x02`) and `bluez5.a2dp.ssc.mode = uhq` |

Without the "unlimited" flag (`0x08`) from the headphones, the top bitrate is 128 kbps, as on a phone.

> [!NOTE]
> Forcing a mode is **experimental and untested**. Add this to WirePlumber's Bluetooth properties
> (for example in `~/.config/wireplumber/wireplumber.conf.d/51-ssc.conf`):
>
> ```
> monitor.bluez.properties = {
>   bluez5.a2dp.ssc.mode = 44100   # auto | hifi | 44100 | 48000 | uhq
> }
> ```

## Other distributions

`install.sh` does what the Arch package does: it installs the sources, the rebuild script and a
package-manager hook, then builds the plugin. It has **not been tested** yet, so please report how it goes.

**Debian / Ubuntu**

```bash
sudo apt install build-essential curl libspa-0.2-dev libbluetooth-dev
git clone https://github.com/enaimami/pipewire-codec-ssc && cd pipewire-codec-ssc
sudo ./install.sh
systemctl --user restart wireplumber
```

The hook is an apt `DPkg::Post-Invoke` entry ([packaging/debian](packaging/debian)).

**Fedora**

```bash
sudo dnf install gcc curl pipewire-devel bluez-libs-devel libdnf5-plugin-actions
git clone https://github.com/enaimami/pipewire-codec-ssc && cd pipewire-codec-ssc
sudo ./install.sh
systemctl --user restart wireplumber
```

The hook is a dnf `actions` plugin entry ([packaging/fedora](packaging/fedora)). On dnf4, install
`python3-dnf-plugin-post-transaction-actions` instead.

**Anything else**

Install a C compiler, `curl`, PipeWire's SPA headers (`/usr/include/spa-0.2`) and BlueZ headers, run
`sudo ./install.sh`, and after each PipeWire upgrade run `sudo /usr/lib/pipewire-codec-ssc/rebuild`.

Uninstall with `sudo ./install.sh --uninstall`.

## Troubleshooting

**No sound and no A2DP profiles after restarting PipeWire/WirePlumber.**
The Buds sometimes keep only the call (HFP) connection. This also happens with AAC and SBC. Disconnect and
reconnect the Buds:

```bash
bluetoothctl disconnect XX:XX:XX:XX:XX:XX && bluetoothctl connect XX:XX:XX:XX:XX:XX
```

**SSC disappeared after a PipeWire upgrade.**
Look for `pipewire-codec-ssc: WARNING` in the upgrade output, then rebuild by hand:

```bash
sudo /usr/lib/pipewire-codec-ssc/rebuild --force
systemctl --user restart wireplumber
```

The usual cause is no network during the upgrade (the five headers could not be downloaded).

**The Buds connect with AAC.**
On the first connection PipeWire prefers AAC. Select the SSC profile once; WirePlumber remembers it.

**Remove it.**
`sudo pacman -R pipewire-codec-ssc` (Arch) or `sudo ./install.sh --uninstall`, then
`systemctl --user restart wireplumber`.

## FAQ

**Does this work with headphones other than Galaxy Buds?**
With any A2DP sink that advertises the SSC vendor codec. Galaxy Buds are the main ones.

**Why borrow the LC3plus slot instead of adding a real codec ID?**
A new codec ID means patching and rebuilding PipeWire itself. Borrowing a slot that distributions leave
empty works with stock PipeWire today. Upstreaming SSC into PipeWire would be the proper long-term fix.

**Is this affiliated with Samsung?**
No. It is an independent interoperability project.

## Repository layout

```
src/a2dp-codec-ssc.c                 the PipeWire codec plugin
scripts/pipewire-codec-ssc-rebuild   version-aware rebuild script (all distributions)
packaging/arch/                      PKGBUILD, pacman hook
packaging/debian/                    apt hook
packaging/fedora/                    dnf4 / dnf5 hooks
install.sh                           installer for non-Arch distributions
scripts/get-ssc-helper.sh            downloads, verifies and starts the latest helper
helper/                              SSC Helper desktop app (Go + Fyne)
.github/workflows/release.yml        builds the helper and publishes releases on tags
```

## Credits

* **[WillyBilly06](https://github.com/WillyBilly06)** reverse-engineered SSC and wrote the
  [encoder](https://github.com/WillyBilly06/samsung-ssc-encoder) and
  [decoder](https://github.com/WillyBilly06/samsung-ssc-decoder). The research notes on Samsung's A2DP
  stack in the decoder repository define this plugin's packet format and bitrate behaviour. None of this would exist without that work.
* **PipeWire** for a codec-plugin architecture clean enough to slot a new codec into.
* SSC is built on CELT from **Opus** (Xiph.Org and contributors).

## License

The plugin, scripts and packaging are [MIT](LICENSE). The SSC encoder is
[BSD-3-Clause](https://github.com/WillyBilly06/samsung-ssc-encoder/blob/main/LICENSE) and is downloaded
from its own repository at build time. Its license, including the Opus notice, is installed alongside
the plugin.

<sub>Samsung, Galaxy and Galaxy Buds are trademarks of Samsung Electronics Co., Ltd. This project is
independent and is not affiliated with or endorsed by Samsung.</sub>
