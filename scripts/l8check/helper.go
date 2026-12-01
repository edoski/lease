package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// helper runs one of the suite's roles: the processes its recipes and
// commands start. Every role takes the run's token as its last argument,
// so the suite finds exactly its own processes.
func helper(args []string) {
	if len(args) == 0 {
		os.Exit(2)
	}
	arg := func(i int) string {
		if i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	switch args[0] {
	case "serve": // serve <port> <token>: answer HTTP on a loopback port
		ln, err := net.Listen("tcp", "127.0.0.1:"+arg(0))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") }))
	case "launch": // launch <port> <home> <token>: a launcher; its leaf serves, it exits
		self, _ := os.Executable()
		cmd := exec.Command(self, "helper", "serve", arg(0), arg(2))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			os.Exit(1)
		}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if c, err := net.Dial("tcp", "127.0.0.1:"+arg(0)); err == nil {
				c.Close()
				break
			}
		}
		b, _ := json.Marshal(map[string]any{"url": "http://127.0.0.1:" + arg(0), "pid": cmd.Process.Pid})
		fmt.Println(string(b))
	case "stophook": // stophook <home>: a graceful stop that records itself
		f, err := os.OpenFile(arg(0)+"/stops", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			fmt.Fprintln(f, time.Now().Format(time.RFC3339Nano))
			f.Close()
		}
	case "envdump": // envdump <file> <token>: write the environment, then stay
		os.WriteFile(arg(0)+".tmp", []byte(strings.Join(os.Environ(), "\n")+"\n"), 0o600)
		os.Rename(arg(0)+".tmp", arg(0))
		time.Sleep(time.Hour)
	case "sleep": // sleep <token>
		time.Sleep(time.Hour)
	case "fetch": // fetch <url|-> <out> <ms> <token>: record the start, wait, fetch, record ok
		appendLine(arg(1), "started")
		ms, _ := strconv.Atoi(arg(2))
		time.Sleep(time.Duration(ms) * time.Millisecond)
		if arg(0) != "-" {
			res, err := http.Get(arg(0))
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			res.Body.Close()
			if res.StatusCode != 200 {
				os.Exit(1)
			}
		}
		appendLine(arg(1), "ok")
	case "apispawn": // apispawn <lease> <root> <out> <token>: spawn envdump through lease-client/1
		self, _ := os.Executable()
		body, _ := json.Marshal(map[string]any{"name": "dumper", "argv": []string{self, "helper", "envdump", arg(2), arg(3)}})
		cmd := exec.Command(arg(0), "api", "spawn", string(body))
		cmd.Env = append(os.Environ(), "LEASE_ROOT="+arg(1))
		out, err := cmd.CombinedOutput()
		fmt.Print(string(out))
		if err != nil {
			os.Exit(1)
		}
	default:
		os.Exit(2)
	}
}

func appendLine(path, line string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		os.Exit(1)
	}
	fmt.Fprintln(f, line)
	f.Close()
}
