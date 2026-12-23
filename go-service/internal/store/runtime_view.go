package store

import (
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
)

// RuntimeDatabasePID returns a local DB process identity when the server
// exposes a readable PID file. Remote servers and unreadable files are
// deliberately unmeasured, even when database operations are ready.
func (d *DB) RuntimeDatabasePID() int {
	cfg, err := mysql.ParseDSN(d.ddlDSN)
	if err != nil {
		return 0
	}
	if cfg.Net != "unix" {
		host, _, err := net.SplitHostPort(cfg.Addr)
		if err != nil {
			return 0
		}
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return 0
		}
	}
	var path string
	if err := d.sql.QueryRow("SELECT @@pid_file").Scan(&path); err != nil {
		return 0
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return pid
}

// RuntimeDatabaseVersion is the version reported by the connected server.
func (d *DB) RuntimeDatabaseVersion() (string, error) {
	var version string
	err := d.sql.QueryRow("SELECT VERSION()").Scan(&version)
	return version, err
}
