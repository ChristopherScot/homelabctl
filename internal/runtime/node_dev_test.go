//go:build unix

package runtime

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// npm run dev must answer in a new node-service, which has no dist/, and
// must serve each change saved to server.ts.
func TestNodeServiceDevServesAFreshScaffold(t *testing.T) {
	if testing.Short() {
		t.Skip("installs the scaffold's npm dependencies")
	}
	for _, tool := range []string{"node", "npm"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s unavailable: %v", tool, err)
		}
	}
	r, err := Get("node-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.Spec = false

	dir := t.TempDir()
	for _, f := range r.Artifacts(p).Files {
		path := filepath.Join(dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(f.Body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	install := exec.CommandContext(t.Context(), "npm", "install", "--no-audit", "--no-fund")
	install.Dir = dir
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("npm install: %v\n%s", err, out)
	}

	port := strconv.Itoa(freePort(t))
	base := "http://127.0.0.1:" + port
	var out bytes.Buffer
	dev := exec.Command("npm", "run", "dev")
	dev.Dir = dir
	dev.Env = append(os.Environ(), "PORT="+port)
	dev.Stdout, dev.Stderr = &out, &out
	// npm, Node's watcher and the server share one process group, so one
	// signal stops all of them.
	dev.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	dev.WaitDelay = 10 * time.Second
	if err := dev.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	// stop returns the output, which is safe to read only after Wait.
	stop := func() string {
		if !stopped {
			stopped = true
			_ = syscall.Kill(-dev.Process.Pid, syscall.SIGTERM)
			_ = dev.Wait()
		}
		return out.String()
	}
	t.Cleanup(func() { stop() })

	if !serves(base+"/healthz", "ok\n", 60*time.Second) {
		t.Fatalf("npm run dev did not answer /healthz within 60s:\n%s", stop())
	}

	server := filepath.Join(dir, "server.ts")
	src, err := os.ReadFile(server)
	if err != nil {
		t.Fatal(err)
	}
	before, after := []byte(`send('svc\n')`), []byte(`send('svc, edited\n')`)
	if !bytes.Contains(src, before) {
		t.Fatalf("server.ts has no %s to edit", before)
	}
	if err := os.WriteFile(server, bytes.Replace(src, before, after, 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if !serves(base+"/", "svc, edited\n", 30*time.Second) {
		t.Fatalf("npm run dev did not serve the saved server.ts within 30s:\n%s", stop())
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// serves reports whether url answers 200 with body want before timeout.
func serves(url, want string, timeout time.Duration) bool {
	client := http.Client{Timeout: 2 * time.Second}
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		res, err := client.Get(url)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err == nil && res.StatusCode == http.StatusOK && string(body) == want {
			return true
		}
	}
	return false
}
