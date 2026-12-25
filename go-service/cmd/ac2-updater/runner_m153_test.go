package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
)

// A test that starts this test binary as the managed child gets the
// launcher's own flag first, so the binary has to know it.
var _ = flag.Bool("update-managed", false, "the launcher's own flag (startManaged)")

// backendFlags parses arguments as the backend does.
func backendFlags(t *testing.T, args []string) (set *flag.FlagSet, data, port *string, managed, updateManaged *bool) {
	t.Helper()
	set = flag.NewFlagSet("backend", flag.ContinueOnError)
	set.SetOutput(io.Discard)
	data = set.String("data", "none", "")
	port = set.String("port", "none", "")
	set.String("tls-cert", "", "")
	managed = set.Bool("managed", false, "")
	updateManaged = set.Bool("update-managed", false, "")
	set.Bool("migration-only", false, "")
	if err := set.Parse(args); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return
}

func TestM153LauncherReadsArgumentsAsTheBackend(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AC2_DATA_DIR", filepath.Join(root, "shared"))
	for _, tc := range []struct {
		args []string
		data string // under root
	}{
		{[]string{"-managed", "-data", "real", "--", "-data", "ignored", "-port", "1"}, "real"},
		{[]string{"-managed", "-data=real", "--", "--data=ignored"}, "real"},
		{[]string{"-managed", "-data", "first", "--data", "real", "-port", "1", "-port=2", "--"}, "real"},
		{[]string{"-data", "real", "word", "-data", "ignored", "-managed"}, "real"},
		{[]string{"-data", "real", "-", "-data", "ignored"}, "real"},
		{[]string{"-port", "-data", "-data", "real"}, "real"},
		{[]string{"-migration-only", "-data", "real", "-port", "7"}, "real"},
		{[]string{"--", "-managed", "-data", "ignored"}, "shared"},
		{[]string{"-tls-cert", "-managed", "--port=3"}, "shared"},
	} {
		data, normalized, err := resolveBackendData(root, tc.args)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(root, tc.data); data != want {
			t.Errorf("%v: data %q, want %q", tc.args, data, want)
		}
		_, parsedData, port, managed, _ := backendFlags(t, normalized)
		if *parsedData != data {
			t.Errorf("%v: the backend reads data %q, the launcher %q", tc.args, *parsedData, data)
		}
		if got := argumentValue(normalized, "data", "none"); got != *parsedData {
			t.Errorf("%v: argumentValue data %q, want %q", tc.args, got, *parsedData)
		}
		if got := argumentValue(normalized, "port", "none"); got != *port {
			t.Errorf("%v: argumentValue port %q, want %q", tc.args, got, *port)
		}
		want := time.Minute
		if *managed {
			want = 210 * time.Second
		}
		if got := readinessTimeout(normalized); got != want {
			t.Errorf("%v: readiness %v, want %v", tc.args, got, want)
		}
	}
	// a flag left without its value keeps what was read before it
	if got := argumentValue([]string{"-port", "5", "-port"}, "port", "none"); got != "5" {
		t.Errorf("a missing value changed the port to %q", got)
	}
}

// The child of a real start gets the launcher's flag as a flag, whatever the
// user's arguments end with, and the user's arguments in their order.
func TestM153ChildGetsTheLauncherFlagBeforeTheUsersArguments(t *testing.T) {
	root := t.TempDir()
	name := "ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	body, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", name), body, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AC2_M153_TEST_CHILD", "1")
	var stdout, stderr bytes.Buffer
	book, err := openStartupLog(filepath.Join(root, "start-m153.log"), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	user := []string{"-test.run=^TestM153ChildHelper$", "--", "-data", "ignored"}
	_, done, err := startManaged(root, user, book)
	if err != nil {
		book.close()
		t.Fatal(err)
	}
	code := exitCode(<-done)
	book.close()
	if code != 0 {
		t.Fatalf("child exit %d: %s%s", code, stdout.String(), stderr.String())
	}
	want := strings.Join(append([]string{"-update-managed"}, user...), "|")
	if got := stdout.String(); !strings.Contains(got, "m153 args "+want) || !strings.Contains(got, "m153 flag true") {
		t.Fatalf("child got %q, want %q", got, want)
	}
	if user[0] != "-test.run=^TestM153ChildHelper$" {
		t.Fatal("the user's arguments were changed")
	}
}

// The report names where this run's start log is when it is not in the data
// folder, and never holds that file's text or the folder's other logs.
func TestM155ReportNamesTheTemporaryStartLog(t *testing.T) {
	data, temporary := filepath.Join(t.TempDir(), "data"), t.TempDir()
	own := filepath.Join(temporary, "start-own.log")
	for name, text := range map[string]string{own: "M155_OWN_LOG", filepath.Join(temporary, "start-other.log"): "M155_OTHER_INSTALLATION"} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AC2_START_LOG", own)
	r := diagnostics.NewReport(data, "test", time.Time{})
	if r.TemporaryStartLog != own {
		t.Fatalf("temporary log %q, want %q", r.TemporaryStartLog, own)
	}
	if len(r.Files) != 2 || !strings.Contains(r.Files[0].Error, "start-logs") {
		t.Fatalf("a missing start log does not name the temporary folder: %+v", r.Files)
	}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"M155_OWN_LOG", "M155_OTHER_INSTALLATION", "start-other.log"} {
		if strings.Contains(string(body), private) {
			t.Errorf("the report holds %s", private)
		}
	}

	// a log in the data folder is in the report itself
	inData := filepath.Join(data, "logs", "start-data.log")
	if err := os.MkdirAll(filepath.Dir(inData), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inData, []byte("M155_DATA_LOG"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AC2_START_LOG", inData)
	r = diagnostics.NewReport(data, "test", time.Time{})
	if r.TemporaryStartLog != "" || r.Files[0].Text != "M155_DATA_LOG" {
		t.Fatalf("a log in the data folder: %q %+v", r.TemporaryStartLog, r.Files[0])
	}
}

func TestM153ChildHelper(t *testing.T) {
	if os.Getenv("AC2_M153_TEST_CHILD") != "1" {
		return
	}
	fmt.Fprintln(os.Stdout, "m153 args "+strings.Join(os.Args[1:], "|"))
	fmt.Fprintln(os.Stdout, "m153 flag "+flag.Lookup("update-managed").Value.String())
	os.Exit(0)
}
