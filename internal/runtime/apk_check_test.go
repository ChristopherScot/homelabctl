package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// javaHome is what JAVA_HOME holds in a case, which decides the javac
// gogio compiles with.
type javaHome int

const (
	noJavaHome  javaHome = iota // unset: gogio uses the javac on PATH
	jreJavaHome                 // a runtime with no bin/javac
	jdkJavaHome                 // a JDK whose bin/javac works
)

// go-mobile's `make apk-check` is documented as checking the tools
// `make apk` needs, so it has to fail when one is missing: a check that
// prints a problem and exits 0 passes in every script that runs it.
// This runs the rendered Makefile with stand-in java, javac and SDK
// directories first on PATH, so the machine's own JDK and Android SDK do
// not decide the result. The NDK is not covered: apk-check leaves it to
// gogio.
func TestGoMobileAPKCheckFailsWhenAToolIsMissingOrTooOld(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skipf("make unavailable: %v", err)
	}
	// The Makefile names this path in SHELL; a bash elsewhere on PATH
	// would not be the one make runs.
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skipf("no /bin/bash, which the Makefile's SHELL names: %v", err)
	}
	makefile := renderedMakefile(t, "go-mobile")

	const (
		jdk17     = `echo 'openjdk version "17.0.9" 2023-10-17' >&2`
		works     = `exit 0`
		cannotRun = `echo 'Unable to locate a Java Runtime.' >&2; exit 1`
	)
	cases := []struct {
		name       string
		java       string // body of the stand-in java on PATH
		javac      string // body of the stand-in javac on PATH
		javaHome   javaHome
		buildTools bool
		wantOK     bool
	}{
		{
			// macOS ships /usr/bin/java and /usr/bin/javac whether or
			// not a JDK is installed.
			name:       "java and javac stubs without a JDK",
			java:       cannotRun,
			javac:      cannotRun,
			buildTools: true,
			wantOK:     false,
		},
		{
			name:       "JDK 8",
			java:       `echo 'java version "1.8.0_392"' >&2`,
			javac:      works,
			buildTools: true,
			wantOK:     false,
		},
		{
			// d8 is Java 11 bytecode, so 11 builds an APK.
			name:       "JDK 11",
			java:       `echo 'openjdk version "11.0.22" 2024-01-16' >&2`,
			javac:      works,
			buildTools: true,
			wantOK:     true,
		},
		{
			name:       "SDK without build-tools",
			java:       jdk17,
			javac:      works,
			buildTools: false,
			wantOK:     false,
		},
		{
			// gogio uses $JAVA_HOME/bin/javac when JAVA_HOME is set,
			// so a javac on PATH does not save it.
			name:       "JAVA_HOME is a runtime without javac",
			java:       jdk17,
			javac:      works,
			javaHome:   jreJavaHome,
			buildTools: true,
			wantOK:     false,
		},
		{
			name:       "JAVA_HOME is a JDK, PATH has only a javac stub",
			java:       jdk17,
			javac:      cannotRun,
			javaHome:   jdkJavaHome,
			buildTools: true,
			wantOK:     true,
		},
		{
			name:       "JDK 17 and build-tools",
			java:       jdk17,
			javac:      works,
			buildTools: true,
			wantOK:     true,
		},
		{
			name:       "JDK 21 behind a JAVA_TOOL_OPTIONS notice",
			java:       `echo 'Picked up JAVA_TOOL_OPTIONS: -Xmx1g' >&2; echo 'openjdk version "21-ea" 2023-09-19' >&2`,
			javac:      works,
			buildTools: true,
			wantOK:     true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "Makefile"), makefile)

			bin := t.TempDir()
			writeStandIn(t, bin, "java", tc.java)
			writeStandIn(t, bin, "javac", tc.javac)
			writeStandIn(t, bin, "python3", "exit 0")
			sdk := t.TempDir()
			if tc.buildTools {
				if err := os.MkdirAll(filepath.Join(sdk, "build-tools", "34.0.0"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			cmd := exec.Command("make", "--no-print-directory", "apk-check")
			cmd.Dir = dir
			cmd.Env = append(environWithout("PATH", "ANDROID_HOME", "BUILD_TOOLS", "JAVA_HOME",
				"MAKEFLAGS", "MFLAGS", "GNUMAKEFLAGS", "MAKELEVEL", "MAKEFILES"),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"ANDROID_HOME="+sdk,
			)
			if tc.javaHome != noJavaHome {
				home := t.TempDir()
				if tc.javaHome == jdkJavaHome {
					if err := os.MkdirAll(filepath.Join(home, "bin"), 0o755); err != nil {
						t.Fatal(err)
					}
					writeStandIn(t, filepath.Join(home, "bin"), "javac", works)
				}
				cmd.Env = append(cmd.Env, "JAVA_HOME="+home)
			}
			out, err := cmd.CombinedOutput()
			if gotOK := err == nil; gotOK != tc.wantOK {
				t.Errorf("make apk-check succeeded = %v, want %v (err: %v)\n%s", gotOK, tc.wantOK, err, out)
			}
		})
	}
}

// writeStandIn writes an executable shell script named name in dir.
func writeStandIn(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// environWithout is the test process's environment minus the named
// variables.
func environWithout(names ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !slices.Contains(names, name) {
			env = append(env, kv)
		}
	}
	return env
}
