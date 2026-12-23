package main

import (
	"log"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// mariadbBufferPoolFlag is -mariadb-buffer-pool (empty: not given).
var mariadbBufferPoolFlag string

const gib = uint64(1) << 30

var bufferPoolPattern = regexp.MustCompile(`^[1-9][0-9]*[MG]$`)

// validBufferPoolSize says a buffer pool size is a whole number of MiB or
// GiB ("512M", "1G"; the unit in either case) and gives it upper-cased.
func validBufferPoolSize(s string) (string, bool) {
	v := strings.ToUpper(strings.TrimSpace(s))
	if !bufferPoolPattern.MatchString(v) {
		return "", false
	}
	n, err := strconv.ParseUint(v[:len(v)-1], 10, 64)
	unit := uint64(1) << 20
	if strings.HasSuffix(v, "G") {
		unit = gib
	}
	if err != nil || n > 64*gib/unit || n*unit < 16<<20 {
		return "", false
	}
	return v, true
}

// bufferPoolForRAM is the managed MariaDB's buffer pool for a host with
// total bytes of RAM (0: not known). The automatic allocation is capped at
// 256M on all platforms; Android also caps explicit overrides.
func bufferPoolForRAM(total uint64, _ bool) string {
	var v string
	switch {
	case total == 0:
		v = "128M"
	case total < 2*gib:
		v = "64M"
	case total < 4*gib:
		v = "128M"
	default:
		v = "256M"
	}
	return v
}

func onAndroid() bool {
	return runtime.GOOS == "android" || strings.Contains(os.Getenv("PREFIX"), "com.termux")
}

// defaultMariaDBBufferPool is the buffer pool for this host's RAM.
func defaultMariaDBBufferPool() string {
	return bufferPoolForRAM(totalRAM(), onAndroid())
}

// resolveMariaDBBufferPool picks the buffer pool size: the flag, then the
// AC2_MARIADB_BUFFER_POOL environment variable, then install.json, then the
// size for the host's RAM. A value that is not a size is told in the log and
// skipped. It also says where the value came from.
func resolveMariaDBBufferPool(flagValue, envValue, installValue string, auto func() string) (string, string) {
	for _, c := range []struct{ value, source string }{
		{flagValue, "-mariadb-buffer-pool"},
		{envValue, "AC2_MARIADB_BUFFER_POOL"},
		{installValue, "install.json mariadb_buffer_pool"},
	} {
		if strings.TrimSpace(c.value) == "" {
			continue
		}
		if v, ok := validBufferPoolSize(c.value); ok {
			if onAndroid() {
				n, _ := strconv.ParseUint(v[:len(v)-1], 10, 64)
				if strings.HasSuffix(v, "G") || n > 256 {
					log.Printf("Android buffer pool capped at 256M (requested %s)", v)
					v = "256M"
				}
			}
			return v, c.source
		}
		log.Printf("WARNING: invalid %s buffer-pool size %q; checking the next priority", c.source, c.value)
		continue
	}
	return auto(), "auto"
}

// meminfoTotal reads MemTotal (kB) from /proc/meminfo text.
func meminfoTotal(text string) uint64 {
	for _, line := range strings.Split(text, "\n") {
		rest, ok := strings.CutPrefix(line, "MemTotal:")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			return 0
		}
		kb, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
}
