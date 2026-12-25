# Open890RC

Web remote control for the Kenwood TS-890S. One Go program (a single binary, the
web interface is built in) talks to the transceiver over the LAN (KNS) and gives
every browser in the network the full control. The TS-890 can be switched off and
woken up again remotely using Wake-on-LAN magic packet.

Go is a language optimized for high performance, networking and scaling. It runs
happily on a Raspberry Pi next to the radio or simply use your shack PC (Mac, Linux, Windows).

Open890RC expands the TS-890 with new features like AI based noise cancellation and seamless
integration of an amplifier (SPE Expter, RF2KS, KPA500)). A lot of hams reported problems getting
Kenwoods ARCP890 to work over the internet, since it needs both KNS ports (60000 and 60001) forwarded.
Open890RC solves that limitation: **only one port needs to be open, the web server itself** (TCP, default
8080, changeable). Browser ↔ server runs entirely over this one HTTPS port (including the WebSockets
for control, RX/TX audio, and waterfall).

![How Open890RC fits together: TS-890S, computer running the web server, browsers on laptop and phone](docs/overview.svg)

We recommend connecting the TS-890 to the Pi/PC running the Open890RC server with a cable.
This ensures the fastest UDP/VoIP audio and reliable Wake-on-LAN.

![Open890RC in the browser](docs/browser.png)<br>
<sub>Desktop browser on PC</sub>

<img src="docs/ipad.png" width="640" alt="Open890RC as a web app on an iPad"><br>
<sub>Tablet/iPad web app mode</sub>

<p>
  <img src="docs/iphone1.png" width="200" alt="Open890RC on a phone, analog meter">
  <img src="docs/iphone2.png" width="200" alt="Open890RC on a phone">
  <img src="docs/iphone3.png" width="200" alt="Open890RC on a phone, spectrum and keypad"><br>
  <sub>Android/iPhone web app mode</sub>
</p>

Examples for Server Settings & Browser config:

<p>
  <img src="docs/server_settings.png" width="230" align="top" alt="Server settings: connection to the TS-890">
  <img src="docs/voip_settings.png" width="276" align="top" alt="Settings: RX audio">
  <img src="docs/audio_delay.png" width="168" align="top" alt="RX audio delay window">
</p>

## Features

- Remote TS-890 power on/off (via Wake-on-LAN)
- **No client software required, your station inside a webbrowser**
- **Multiclient (optional share station with friends/club)** Several users at same time!
- **Integrated User Chat** Station users can chat together while connected
- Granular users rights for TX, PA & Admin (ideal for new radio amateurs or SWLs who dont own proper trx/antenna)
- Frequency (digit wheel, direct entry, click/drag on the waterfall), mode, bands, VFO A/B
- AGC, ATT, preamp, antenna, NR, NB1/NB2 with their settings, beat canceller, RX/TX equalizer,
  speech processor, antenna tuner
- **AI based noise reduction based on RNNoise project** (the AI NR step of the NR button)
- Audio filters: width/shift, hi/lo cut, APF (CW), live graph of the passband
- S meter, power, SWR and ALC, as bars or as an analog needle instrument
- Band scope: spectrum and waterfall with max hold, smoothing and level controls
- RX audio in the browser (raw PCM or Opus codec), TX audio from the browser microphone
- Interface languages: **English, German, Italian, Spanish, French, Dutch**
- Optional SPE Expert 1.5K amplifier control over a serial port (on/off, tune, standby/operate, power level, Antenna port)
- RF2K-S, KPA500 integration is experimental   

## Download latest  

https://github.com/aneitzel/open890rc/releases

Please consider supporting! If you find it useful and want to support development (I’m collecting for a Pi 5, or just buy me a coffee). You will be mentioned on the Supporters list. Thank you!

[<img src="docs/donate.png" alt="Donate via PayPal" height="32">](https://www.paypal.com/donate/?hosted_button_id=5FCTSTA468NJ6)

## What you need

- **A TS-890S** KNS enabled, KNS account set up on the radio.
  If the account is a KNS *administrator*, tick "KNS Admin" in the settings,
  otherwise the login is refused.
- **A computer** that stays on in the same network as TS890 (a Raspberry Pi4 is ideal).
  No other software is needed.

## Quick start

1. Download or build the binary for your system (see below) and start it:

   ```sh
   ./open890rc
   ```

   Without any option it prints a short help. Everything can also be set later in
   the browser.

2. Open `https://<address-of-the-computer>:8080` in a browser. The first visit
   shows a certificate warning, see [HTTPS](#https).

3. Click the settings button (top left), enter the IP address of the TS-890, the
   KNS user and password, and connect. The server remembers the settings in
   `open890rc-config.json` (in the folder the program runs in).

Optional command line options (every `-kns…` option has an environment variable too):

| Option | Meaning |
|---|---|
| `-knsip`, `-knstcpport`, `-knsvoipport` | radio address, KNS port (60000) and VoIP port (60001) |
| `-knsuser`, `-knspass`, `-knsadm` | KNS login and whether it is an administrator account |
| `-speport`, `-spebaud` | serial port and baud rate of an SPE Expert amplifier |
| `-web` | address of the web interface, default `:8080` |
| `-config` | file with the remembered settings, default `open890rc-config.json` |
| `-no-tls` | plain HTTP instead of HTTPS (audio then only works from `localhost`) |

## HTTPS

All modern Browsers only allow audio playback and microphone access on secure pages,
so the server uses HTTPS. On first start it creates its own certificate authority
and a server certificate for the host name and all IP addresses of the machine.
To get rid of the browser warning, install that CA once on each device: open
**Settings** (gear next to AUDIO) → **HTTPS**, download the certificate and add
it to the trusted certificates of your browser or system. After that the warning stays
away, even when the server certificate is renewed (new IP address, expiry).

Keep `open890rc-ca.pem` and `open890rc-ca-key.pem` (created next to the program).
If they are lost, a new CA is made and has to be installed again.

## Use it as a web app on the iPhone

Open Open890RC from the Home Screen like a normal app, without the Safari address bar.
Once the HTTPS certificate is installed (see above):

1. Open `https://<address-of-the-computer>:8080` in **Safari** (not in another browser app).
   Install and trust the HTTPS certificate first, see [HTTPS](#https).
2. Tap the **Share** button (square with arrow) in the toolbar.
3. Scroll down and choose **Add to Home Screen**.
4. Keep the name or change it, switch **Open as Web App** on, then tap **Add**.
5. Start Open890RC from the new icon on the Home Screen.

Audio keeps playing when the screen is locked. Media buttons (headset, lock screen, CarPlay) are connected:
play/pause, and the skip buttons tune the frequency up or down by 1 kHz.

## Use it as a web app on Android (Chrome)

1. Install the HTTPS certificate first, see [HTTPS](#https) (Open890RC Settings, HTTPS page).
2. Open `https://<address-of-the-computer>:8080` in **Chrome** and tap the browser menu (three dots).
3. Choose **Install app** (or **Add to Home screen** and then **Install**). A shortcut on the Home Screen is created.
4. Start Open890RC from the new icon on the Home Screen.

## Users and access

Browsers in the local network need no login and count as administrators.
Everybody else (for example over a VPN or the internet) has to log in with a user
that an administrator creates in the settings. Put the server behind your own
protection (VPN such as Tailscale, or a reverse proxy) before exposing it to the
internet, and use at least a strong password.

## Run as a service on the Raspberry Pi

So Open890RC starts automatically on every boot and restarts itself if it
ever crashes (instructions below assumes your pi is named pi):

1. Create the target folder and copy the binary into it (adjust the source
   path to wherever you downloaded/unzipped it):

   ```sh
   sudo mkdir -p /home/pi/open890rc
   sudo cp ~/Downloads/open890rc_pi_arm64/open890rc /home/pi/open890rc/open890rc-pi
   sudo chmod +x /home/pi/open890rc/open890rc-pi
   ```

2. Create the systemd service file:

   ```sh
   sudo nano /etc/systemd/system/open890rc.service
   ```

   Paste this content, then save (Ctrl+O, Enter, Ctrl+X):

   ```ini
   [Unit]
   Description=open890rc - web remote control for Kenwood TS-890S
   After=network-online.target
   Wants=network-online.target

   [Service]
   Type=simple
   User=pi
   Group=pi
   WorkingDirectory=/home/pi/open890rc
   ExecStart=/home/pi/open890rc/open890rc-pi
   Restart=always
   RestartSec=3
   SupplementaryGroups=dialout

   [Install]
   WantedBy=multi-user.target
   ```

3. Enable and start it:

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now open890rc.service
   ```

4. Check it's running:

   ```sh
   systemctl status open890rc.service
   journalctl -u open890rc -f
   ```

Credentials via options/environment variables are not needed; after setup in
the browser the service stores them itself in `open890rc-config.json`. If
you still want to set them via variables, add an `EnvironmentFile=` line to
the `[Service]` section above.

## Building

You need Go (see `go.mod`). The program has no C dependencies, so it can be
cross compiled for every target:

```sh
go build -trimpath -ldflags="-s -w" -o open890rc ./cmd/open890rc

GOOS=linux   GOARCH=arm64 go build -o open890rc-pi  ./cmd/open890rc   # Raspberry Pi
GOOS=linux   GOARCH=amd64 go build -o open890rc-linux ./cmd/open890rc
GOOS=windows GOARCH=amd64 go build -o open890rc.exe ./cmd/open890rc
GOOS=darwin  GOARCH=arm64 go build -o open890rc-mac ./cmd/open890rc
```

## License

Copyright (C) 2026 André Neitzel (HB9INA).

Open890RC is free software: you can redistribute it and/or modify it under the
terms of the [GNU General Public License, version 3](LICENSE). It is distributed
without any warranty. The FT8 decoder library
[go-ft8](https://github.com/ColonelBlimp/go-ft8) is GPL-3.0, which is why the
program as a whole is too. If you pass on a binary, you also have to offer its
source code. The licenses of the third-party components are collected in
[THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES).
The Digital-7 font is not covered by the GPL: it is free for personal use only.

> **Disclaimer.** Open890RC is an unofficial, independent project. It is not
> made, endorsed or supported by Kenwood or JVCKENWOOD. Kenwood, TS-890 and all
> other product names, logos and trademarks belong to their respective owners
> and are used only to identify the equipment this software works with. Use it
> at your own risk; no warranty of any kind.

## Credits

- Protocol knowledge and reference: [open890](https://github.com/tonyc/open890)
  by Tony Collen (MIT license), whose work inspired this project, and its
  `kenwood-ts890` documentation.
- [Kenwood TS-890S PC command reference](https://www.kenwood.com/) for the CAT commands.
- [go-ft8](https://github.com/ColonelBlimp/go-ft8) (GPL-3.0) for FT8, with [gonum](https://www.gonum.org) (BSD-3-Clause).
- [gorilla/websocket](https://github.com/gorilla/websocket) (BSD-3-Clause),
  [gopus](https://github.com/thesyncim/gopus) (BSD-3-Clause),
  [go-serial](https://github.com/bugst/go-serial) (BSD-3-Clause),
  [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys) (BSD-3-Clause).
- [RNNoise](https://github.com/xiph/rnnoise) (BSD-3-Clause, Xiph.Org) in the
  WebAssembly build of [@jitsi/rnnoise-wasm](https://github.com/jitsi/rnnoise-wasm) (Apache-2.0)
  for the optional RX noise suppression.
- The font *Digital-7* by Sizenko Alexander ([styleseven.com](http://www.styleseven.com/)),
  free for non-commercial use, for the frequency display.

73 de André HB9INA
