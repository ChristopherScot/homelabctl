# go-mobile

Build the interface in Go with [Gio](https://gioui.org/). Run the app
in a desktop window while you work, then install an Android APK to
check the layout, keyboard and touch controls on a phone.

```sh
homelabctl init myapp --runtime go-mobile
cd myapp
go run .
```

The starter shows a title, a counter, a **Tap me** button and the build
version. Gio draws its own widgets, so the controls look the same on
both platforms and don't inherit the phone's Material You theme.

The scaffold ships an Android workflow. [Gio also supports iOS](https://gioui.org/doc/install/ios),
which needs Xcode and separate signing and provisioning. With an Apple
[Personal Team](https://developer.apple.com/help/account/basics/about-your-developer-account),
the provisioning profile expires after seven days. You then need to
rebuild and reinstall the app.

## Drawing a frame

In `main.go`, `loop` waits for window events. For each `app.FrameEvent`
it calls `ui.layout`, then submits the drawing operations. Gio uses
immediate mode. Describe the layout for the current frame and keep
persistent state in `ui`.

```go
type ui struct {
	count  int
	button widget.Clickable
}
```

At the start of `layout`, drain the button's pending clicks before
drawing the counter. Each successful call to `Clicked` consumes one
click or tap.

```go
for u.button.Clicked(gtx) {
	u.count++
}
```

The vertical `layout.Flex` draws the result of `describe(u.count)`.
That function lives in `state.go`. Test the text it returns for zero,
one and several taps without starting a window. The initial
`scaffold_test.go` checks only that the version string has a default.

For another control, add its state field to `ui` and call the widget's
`Layout` method in the frame.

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

`make build` compiles a desktop binary. `make regen` runs `go mod tidy`.
You own the source files. There are no service manifests to render.

The [workflow](../../internal/runtime/templates/go-mobile/workflow.yaml)
installs the desktop build dependencies on Linux and sets
`EGL_PLATFORM=surfaceless` for `make test`. That lets you add headless
rendering tests in CI. The job runs on Ubuntu and doesn't test an
Android device.

## Building an APK

Set `ANDROID_HOME` to your Android SDK directory. Match CI's JDK 17,
Android platform 34, build tools 34.0.0 and NDK 26.1.10909125.
The [Gio Android guide](https://gioui.org/doc/install/android) mentions
Java 8. Use JDK 17 for the SDK tools in this workflow. You'll also
need Python 3 and the directory where `go install` writes executables
on your `PATH`.

```sh
make apk-check
make apk
```

`make apk-check` reports the Java version and looks for `gogio`.
The build checks the SDK path, build tools and Python, and installs
`gogio` if missing. `make apk` calls `make build TARGET=apk`.
The [Makefile](../../internal/runtime/templates/go-mobile/Makefile.tmpl)
defaults to `MINSDK=31`.

The build repacks the native libraries uncompressed on 16 KiB
boundaries, signs the APK and verifies it with `apksigner`. It checks
the contents with `check_apk.py` before reporting success. The result
is `myapp.apk`. Local builds reuse `~/.android/debug.keystore`, creating
it on the first build.

## Releasing

Set the first line of `VERSION` to a three-part version such as
`v0.2.0`. After tests and the desktop build pass on `main`, the release
job checks for `v0.2.0`, or `myapp/v0.2.0` in a monorepo. If the release
is missing, CI builds the APK and publishes it with `checksums.txt`.
A manual run on `main` can retry a failed release.

The Makefile passes `major.minor.patch.versionCode` to `gogio`. CI
uses the workflow run number for the last part. Local builds default
to `1`. For a later local build, choose a higher
[Android version code](https://developer.android.com/studio/publish/versioning)
with a command such as `make apk VERSION_CODE=2`.

### Installing and upgrading

Download `myapp.apk` from the GitHub release and open it on your phone.
Android may ask for permission to install from that source.

**Back up any app data you need before uninstalling.** Fresh CI runners
create different debug keys. Android checks the
[signing certificate](https://developer.android.com/studio/publish/app-signing)
on an update. If the key changed, uninstall the old build before
installing the new one. Uninstalling can erase local data.

For in-place updates, keep a stable signing key and configure the build
to use it securely. Keep the application ID stable too. The scaffold
derives `APPID` in the Makefile from the Go module path. Changing it
installs a separate app.
