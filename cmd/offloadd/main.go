package main

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"offload.dev/offload/internal/server"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const socket = "/tmp/offload.sock"

func env(k string, n int) int {
	if v, e := strconv.Atoi(os.Getenv(k)); e == nil && v > 0 {
		return v
	}
	return n
}
func main() {
	if len(os.Args) == 2 && os.Args[1] == "bridge" {
		c, e := net.Dial("unix", socket)
		if e != nil {
			log.Fatal(e)
		}
		go func() { io.Copy(c, os.Stdin); c.(*net.UnixConn).CloseWrite() }()
		io.Copy(os.Stdout, c)
		return
	}
	b, e := exec.Command("docker", "info", "--format", "{{json .}}").CombinedOutput()
	var info struct {
		SecurityOptions                     []string
		CgroupVersion, CgroupDriver         string
		MemoryLimit, CpuCfsQuota, PidsLimit bool
	}
	if e != nil || json.Unmarshal(b, &info) != nil || !strings.Contains(strings.Join(info.SecurityOptions, " "), "rootless") || info.CgroupVersion != "2" || info.CgroupDriver != "systemd" || !info.MemoryLimit || !info.CpuCfsQuota || !info.PidsLimit {
		log.Fatalf("need rootless Docker, systemd cgroups v2 with CPU/memory/PIDs: %s", b)
	}
	base := os.Getenv("OFFLOAD_DATA")
	if !strings.HasPrefix(base, "/") || strings.ContainsAny(base, ",:") {
		log.Fatal("invalid OFFLOAD_DATA")
	}
	s, e := server.Open(base, server.Limits{CPUs: env("CPUS", 2), Memory: env("MEMORY_GIB", 2), Slots: env("SLOTS", 1), Budget: env("STORAGE_GIB", 15), Days: env("WORKSPACE_DAYS", 30), Logs: env("JOB_DAYS", 14)}, server.Docker{Base: base})
	if e != nil {
		log.Fatal(e)
	}
	os.Remove(socket)
	l, e := net.Listen("unix", socket)
	if e != nil {
		log.Fatal(e)
	}
	go func() {
		for range time.Tick(time.Hour) {
			s.Maintain()
		}
	}()
	for {
		conn, e := l.Accept()
		if e != nil {
			log.Fatal(e)
		}
		go s.Serve(conn)
	}
}
