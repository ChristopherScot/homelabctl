package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// go-mobile's `make apk-check` is documented as the answer to "is the
// toolchain here?", so it has to fail when the toolchain is not: a check
// that prints a problem and exits 0 passes in every script that runs it.
// This runs the rendered Makefile with stand-in java and SDK directories
// first on PATH, so the machine's own JDK and Android SDK do not decide
// the result.
func TestGoMobileAPKCheckFailsOnWhatWouldFailTheBuild(t *testing.T) {
	for _, tool := range []string{"make", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s unavailable: %v", tool, err)
		}
	}
	makefile := renderedMakefile(t, "go-mobile")

	const jdk17 = `echo 'openjdk version "17.0.9" 2023-10-17' >&2`
	cases := []struct {
		name       string
		java       string // body of the stand-in java
		buildTools bool
		wantOK     bool
	}{
		{
			// macOS ships /usr/bin/java whether or not a JDK is installed.
			name:       "java stub without a JDK",
			java:       `echo 'Unable to locate a Java Runtime.' >&2; exit 1`,
			buildTools: true,
		},
		{
			name:       "JDK 8",
			java:       `echo 'java version "1.8.0_392"' >&2`,
			buildTools: true,
		},
		{
			// d8 is Java 11 bytecode, so 11 builds an APK.
			name:       "JDK 11",
			java:       `echo 'openjdk version "11.0.22" 2024-01-16' >&2`,
			buildTools: true,
			wantOK:     true,
		},
		{
			name: "SDK without build-tools",
			java: jdk17,
		},
		{
			name:       "JDK 17 and build-tools",
			java:       jdk17,
			buildTools: true,
			wantOK:     true,
		},
		{
			name:       "JDK 21 behind a JAVA_TOOL_OPTIONS notice",
			java:       `echo 'Picked up JAVA_TOOL_OPTIONS: -Xmx1g' >&2; echo 'openjdk version "21-ea" 2023-09-19' >&2`,
			buildTools: true,
			wantOK:     true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "Makefile"), makefile)

			bin := t.TempDir()
			for name, body := range map[string]string{"java": tc.java, "python3": "exit 0"} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			sdk := t.TempDir()
			if tc.buildTools {
				if err := os.MkdirAll(filepath.Join(sdk, "build-tools", "34.0.0"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			cmd := exec.Command("make", "--no-print-directory", "apk-check")
			cmd.Dir = dir
			cmd.Env = append(environWithout("PATH", "ANDROID_HOME", "BUILD_TOOLS", "MAKEFLAGS", "MFLAGS", "MAKELEVEL"),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"ANDROID_HOME="+sdk,
			)
			out, err := cmd.CombinedOutput()
			if gotOK := err == nil; gotOK != tc.wantOK {
				t.Errorf("make apk-check succeeded = %v, want %v (err: %v)\n%s", gotOK, tc.wantOK, err, out)
			}
		})
	}
}

// environWithout is the test process's environment minus the named
// variables.
func environWithout(names ...string) []string {
	var env []string
next:
	for _, kv := range os.Environ() {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue next
			}
		}
		env = append(env, kv)
	}
	return env
}
