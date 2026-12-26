# go-mobile

Develop a [Gio](https://gioui.org/) app in a desktop window. Install
the Android APK to try the layout, keyboard and touch controls on a phone.

```sh
homelabctl init myapp --runtime go-mobile
cd myapp
go run .
```

The starter displays a title, counter, **Tap me** button and build
version. Gio draws the same controls on both platforms, independent
of the phone's Material You theme.

The workflow builds for Android. [Gio also supports iOS](https://gioui.org/doc/install/ios)
with Xcode and separate signing and provisioning. An Apple
[Personal Team](https://developer.apple.com/help/account/basics/about-your-developer-account)
profile expires after seven days. Rebuild and reinstall when it expires.

## Drawing a frame

On each `app.FrameEvent`, `loop` in `main.go` calls `ui.layout` and submits
the drawing operations. Gio uses immediate mode. Describe each frame
in `layout` and keep state that lasts across frames in `ui`.

```go
type ui struct {
	count  int
	button widget.Clickable
}
```

Each call to `Clicked` consumes at most one tap. Drain pending taps
before drawing the counter.

```go
for u.button.Clicked(gtx) {
	u.count++
}
```

The vertical `layout.Flex` displays `describe(u.count)`. Test that function
in `state.go` for zero, one and several taps without opening a window.
The starter test covers only the default version string.

For each control, keep its state in `ui` and call `Layout` each frame.

| Control | Constructor | State |
| --- | --- | --- |
| Heading | `material.H4(th, "text")` | None |
| Body text | `material.Body1(th, "text")` | None |
| Button | `material.Button(th, &u.button, "Tap me")` | `widget.Clickable` |
| Text box | `material.Editor(th, &u.editor, "hint")` | `widget.Editor` |
| Checkbox | `material.CheckBox(th, &u.check, "label")` | `widget.Bool` |
| Scrolling list | `material.List(th, &u.list)` | `widget.List` |

## Testing on the desktop

```sh
make test
make build
make regen
```

`make build` produces a desktop binary. `make regen` runs `go mod tidy`.
There are no service manifests to render.

The [test job](../../internal/runtime/templates/go-mobile/steps.yaml)
installs the desktop dependencies on Ubuntu and sets
`EGL_PLATFORM=surfaceless` for headless tests. Test Android on a device.

## Building an APK

Point `ANDROID_HOME` at the SDK. CI installs Android platform 34, build
tools 34.0.0 and NDK 26.1.10909125. The build can pick newer versions
already installed on the runner. The [Gio Android guide](https://gioui.org/doc/install/android)
mentions Java 8. Use JDK 17 to match the workflow's SDK tools.
Install Python 3 and put the directory where `go install` writes binaries
on your `PATH`.

```sh
make apk-check
make apk
```

`make apk-check` checks that `ANDROID_HOME` and `BUILD_TOOLS` are set,
`java -version` succeeds and Python 3 is on your `PATH`. Older Makefiles
may only report the Java version and whether `gogio` is installed.

`make apk` runs `make build TARGET=apk`, which checks the tools and
installs `gogio` if needed. The
[Makefile](../../internal/runtime/templates/go-mobile/Makefile.tmpl)
defaults to `MINSDK=31`.

The build stores native libraries uncompressed on 16 KiB boundaries,
signs `myapp.apk` and checks it with `apksigner` and `check_apk.py`.
Local builds create `~/.android/debug.keystore` once and reuse it.

## Releasing

Set the first line of `VERSION` to a three-part version such as
`v0.2.0`. After tests and the desktop build pass on `main`, the release
job checks for `v0.2.0`, or `myapp/v0.2.0` in a monorepo. If the release
is missing, CI builds the APK and publishes it with `checksums.txt`.
If a release fails after its tag is pushed, rerun the workflow run that
pushed the tag. If that run can no longer be rerun, or a later `VERSION`
has already released, delete the tag instead, and bump `VERSION` if it
still names that version.

The Makefile passes `major.minor.patch.versionCode` to `gogio`. CI
uses the workflow run number for the last part. Local builds default
to `1`. For a later local build, choose a higher
[Android version code](https://developer.android.com/studio/publish/versioning)
with a command such as `make apk VERSION_CODE=2`.

### Installing and upgrading

Download `myapp.apk` from the GitHub release and open it on your phone.
Android may ask for permission to install from that source.

Back up local data before uninstalling. Android checks the
[signing certificate](https://developer.android.com/studio/publish/app-signing)
on each update. Fresh CI runners create different debug keys, so
you may have to uninstall the previous build first. That can erase data.

For in-place updates, keep a stable signing key and configure the build
to use it securely. Keep the application ID stable too. The scaffold
derives `APPID` in the Makefile from the Go module path. Changing it
installs a separate app.
