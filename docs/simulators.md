# iOS and Android simulators

Several people and agents need simulators at the same time, and each one takes memory. LYNK makes one for whoever asks, on the machine with the most room. A Linux machine with x86Sim comes first, so that the Macs stay free.

```sh
lynk simulator add checkout                      # the newest iPhone, for 2 hours
lynk simulator add checkout --device "iPhone Duo" --system 27 --hours 8
lynk simulator add checkout --mac                # only a Mac will do
lynk simulator add checkout --android            # an Android phone, see below
```

Or **Add a simulator** under Simulators on the page. The answer has the machine, the simulator's ID and an address where you use it in a browser. If no machine has room, you wait in line: whoever asked first gets the next one, and the command says who has to go first and what is missing. After half an hour it gives up, or after `--wait MINUTES`.

You can have several at once. There is no fixed number: a Mac takes another one as long as it has 3 GB of memory, 10 GB of disk and one core free. They start one after the other on a Mac, because a new one sets itself up for about a minute with all the power the Mac has left. What you watch stays smooth meanwhile.

```sh
lynk simulator list                              # who has which one until when, and who waits
lynk simulator keep checkout --hours 4           # from now on
lynk simulator rm checkout                       # give it back, or stop waiting or starting
```

Asking again for the same name gives you the same simulator, booted again if it was shut down. When its time is over it is deleted with everything on it, unless somebody watches it at that moment. LYNK never touches a simulator that it did not make. When one goes, the Mac's `~/.local/state/lynk/lynk.log` says who gave it back, or why LYNK removed it: `grep "simulator removed"`.

One that an agent asked for belongs to its T3 thread, together with the subagents of that thread:

- The list and the page show the thread.
- An agent gets at most 4 hours at a time and asks again when it needs longer. With `simulator keep` it gets up to 24, for a person who tries something later, and only for one of its own thread. A person gets up to 72.
- Another thread that takes the same name is refused, unless it adds `--share`. It can't remove the simulator either, and no agent removes one that somebody watches in the browser, unless it adds `--force`.
- Three minutes after the thread is settled, archived or deleted, or its work is merged, the simulator goes too. Merged means: every pull request of the thread is closed, one of them merged, and neither the thread nor a subagent works or went on since. It stays if somebody asked for it after that or watches it. One that somebody kept with `simulator keep` stays until that time is over. If the machine of the thread is away, it stays until its time is over.

A Mac takes part when it has Xcode with an iOS runtime and may do iOS work: `lynk machine set NAME --group ios=allow`, or `ios=deny` to keep it out.

## On Linux, with x86Sim

A Linux machine with a graphics card can run iOS too, with [x86Sim](https://github.com/x86sim/x86sim) and an iOS runtime in `~/.local/share/x86sim`. LYNK sees it and gives out its iPhones like those of a Mac. The differences:

- It runs an app that was built for the simulator (`-sdk iphonesimulator`, arm64), but builds none. Build on a Mac, copy the `.app` there and use `x86sim --phone NAME install PATH.app`, `launch BUNDLE_ID`, `snapshot`, `tap @e3` and `screenshot FILE.png` there. `xcrun simctl`, Xcode and XCUITest need `--mac`.
- An iPhone Duo starts folded. Unfold it with the hinge beside its picture, or there with `echo '{"steps":[{"sim_fold":{"pose":"open"}}]}' | x86sim --phone NAME flow run /dev/stdin`. The other poses are `closed`, `half-portrait` and `half-landscape`.
- It takes as many at once as `~/.config/x86sim/limits.env` says.
- The first one of a device and system takes a few minutes. LYNK saves it, and the next ones start from there in about 20 seconds.
- Its picture comes from the page of x86Sim. That needs a site once: `lynk site publish simulators 7380 --on MACHINE --keep -- x86sim serve --require-token`. The address holds a key for one iPhone, for 12 hours.

## Android

```sh
lynk simulator add checkout --android            # a Pixel 10 with the newest Android there is
lynk simulator add checkout --android --device "Pixel Tablet" --system 17
```

Everything else is the same: the line, the time, the thread, `list`, `keep`, `rm`, `open` and the page. A name is one simulator, so an iPhone and an Android need two names. Without `--android` you always get iOS.

It runs on Linux, in Google's emulator. The answer has the `adb` command for this one, to use on the machine it names. Copy the `.apk` there first:

```sh
ADB install APP.apk
ADB shell am start -n PACKAGE/ACTIVITY
ADB shell uiautomator dump /sdcard/ui.xml        # what is on the screen, with places to tap
ADB shell input tap X Y
ADB exec-out screencap -p > FILE.png
```

- Build for `x86_64`. For React Native: `./gradlew assembleRelease -PreactNativeArchitectures=x86_64`. With the JS inside, it needs no Metro.
- One takes about 6 GB of memory. LYNK starts it only when 10 GB are free, so that 4 GB stay for the rest of the machine, and gives other services the processor first. A new one is ready in about 20 seconds.
- It is no real phone: no camera, no sound, no calls, and it draws without the graphics card. The system has Google Play services but nobody is signed in. Check payments, push messages, speed and the camera on a real one.
- The picture has up to 60 frames a second. On a slow network it gets smaller, and sharp again when the network recovers.

A Linux machine (x86_64) takes part when it has these three. LYNK installs none of them:

1. A processor that virtualizes, and an account that may use it: `sudo usermod -aG kvm $USER`, then restart the machine once. `test -w /dev/kvm` says whether it works.
2. Google's [command line tools](https://developer.android.com/studio#command-line-tools-only) in `~/Android/Sdk/cmdline-tools/latest`, or where `ANDROID_HOME` says, and Java for them.
3. The emulator and one or more systems, about 9 GB: `sdkmanager emulator platform-tools "system-images;android-37.2;google_apis;x86_64"`. API level 37.2 is Android 17.2. LYNK offers what is installed, from Android 13 on.

`lynk machine set NAME --group android=deny` keeps a machine out. What an Android said is in `journalctl --user -u ID`.

## Use one in the browser

**Simulators** on the page shows every one with its screen, for whom it is and how long it stays, and who waits for one. Press a running one, also one that LYNK did not make, to use it as large as the page allows, with touch. Pinch with two fingers, or hold Option or Alt and drag with a mouse. `lynk simulator open NAME --on MACHINE` prints the address. Put the page on the home screen of a phone to give the simulator the whole screen.

- Beside the picture: home, turn, take a picture, fold for an iPhone Duo, and back for Android. Android's own gestures from the edges work too.
- One person at a time. Whoever opens it last takes over.
- The picture goes straight from the machine to your browser, encrypted, inside your Tailscale network. It needs a UDP path to that machine and a browser with WebTransport: Safari 26.4, or a current Chrome or Edge.
- A Mac compiles its part once, on the first look and after an update of Xcode. That takes a few seconds. What it said is in `~/.local/state/lynk/simulator.log` there.
