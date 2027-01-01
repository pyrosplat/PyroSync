![PyroSync: your game saves, on every device](docs/header.png)

# PyroSync

Play on one PC, pick up on another. PyroSync keeps your game saves the same on all your devices, using a shared folder you already have. No account and no cloud.

**Windows · Linux (Steam Deck, Bazzite, CachyOS...) · Android**

<img src="docs/app.png" width="71%" alt="PyroSync on a PC, with every device up to date"> <img src="docs/phone.png" width="27%" alt="PyroSync on a phone">

## Get started

1. **Share a folder** called `pyrosync` on your NAS or PC. [How to](https://github.com/pyrosplat/PyroSync/wiki/Shared-folder)
2. **Download** the [latest release](https://github.com/pyrosplat/PyroSync/releases/latest) and start it on each PC.
   - **Windows:** unzip, run `PyroSync.exe`
   - **Linux:** unzip, then `chmod +x pyrosync && ./pyrosync`
3. **Connect:** name the device, press **Find my server**, then **Save**.
4. **Add a game:** press **Find games on this PC**, or choose its save folder.
5. **Settings > Start with Windows / this device**, so it runs by itself.

**Phone (optional):** install `PyroSync.apk` to see saves, settle conflicts and go back to older versions.

## What it does

- Uploads after you save and downloads before you play. Never replaces saves while the game is open.
- Asks which save to keep if you played on two devices. The other one stays in History.
- Backs up before every download, and lets you go back to any version, or just some files.
- Holds back saves that look damaged.
- Tells you when it's safe to switch devices.
- Syncs mods too, if you want, per game and per device.
- Play time, timeline, cover art and themes.
- Updates itself from this page.

## Good to know

- Don't let another tool sync the same save folders.
- Never open your share to the internet. Away from home, use a VPN.
- Windows may warn about an unknown publisher: **More info > Run anyway**.

**Help:** [Wiki](https://github.com/pyrosplat/PyroSync/wiki) · [Common problems](https://github.com/pyrosplat/PyroSync/wiki/Common-problems) · [Build it yourself](https://github.com/pyrosplat/PyroSync/wiki/Build-and-release)

Save locations come from the [Ludusavi manifest](https://github.com/mtkennerly/ludusavi-manifest) (MIT), compiled from PCGamingWiki.

Created by PyroSplat
