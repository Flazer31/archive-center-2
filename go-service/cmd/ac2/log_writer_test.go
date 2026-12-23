package main

import (
	"flag"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// The backend's own start must install the indented log writer. A data path
// with a line break makes runBackend's first log record span lines; its
// continuation must arrive indented on the real stderr.
func TestRunBackendIndentsMultilineLogRecords(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestRunBackendLogHelper", "--")
	cmd.Env = append(os.Environ(), "AC2_LOG_WRITER_CHILD="+t.TempDir())
	out, _ := cmd.CombinedOutput()
	got := strings.ReplaceAll(string(out), "\r\n", "\n")
	if !strings.Contains(got, "\n    [시작] SYNTHETIC_PRIVATE") {
		t.Fatalf("the continuation line is not indented: %q", got)
	}
	if strings.Contains(got, "\n[시작] SYNTHETIC_PRIVATE") {
		t.Fatalf("a quoted line starts a record: %q", got)
	}
}

func TestRunBackendLogHelper(t *testing.T) {
	parent := os.Getenv("AC2_LOG_WRITER_CHILD")
	if parent == "" {
		return
	}
	// under the parent test's temporary folder, which the parent removes
	dir := parent + "\n[시작] SYNTHETIC_PRIVATE"
	// Keep an ephemeral port occupied so the backend exits on its bind check
	// after logging the data path, without starting a server.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	os.Args = []string{os.Args[0], "-data", dir, "-port", port, "-listen", "127.0.0.1"}
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	code := runBackend()
	listener.Close()
	os.Exit(code)
}
