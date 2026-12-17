package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// probeResponse is what an app can observe about its own sandbox from the
// inside. Note that the sandbox does not mount a procfs (the launcher only
// bind-mounts the host's /proc/cpuinfo, see c/sandbox-launcher.c), so this
// endpoint cannot report capabilities, NoNewPrivs or seccomp mode; the
// privileged test asserts those from the host side of /proc/<grain-pid>.
type probeResponse struct {
	UID int      `json:"uid"`
	GID int      `json:"gid"`
	PID int      `json:"pid"`
	Cwd string   `json:"cwd"`
	Env []string `json:"env"`
	// ProcSelfStatus is whether /proc/self/status was readable. It is false
	// in a correct sandbox: there is no procfs inside the chroot.
	ProcSelfStatus bool `json:"procSelfStatus"`
}

// fsResponse reports what the sandbox's filesystem layout looks like from
// inside the app.
type fsResponse struct {
	RootWritable    bool     `json:"rootWritable"`
	RootError       string   `json:"rootError"`
	TmpWritable     bool     `json:"tmpWritable"`
	TmpError        string   `json:"tmpError"`
	VarWritable     bool     `json:"varWritable"`
	VarError        string   `json:"varError"`
	CpuInfoReadable bool     `json:"cpuinfoReadable"`
	CpuInfoError    string   `json:"cpuinfoError"`
	ProcEntries     []string `json:"procEntries"`
}

// writable reports whether dir accepts a new file, and why not if it does not.
func writable(dir string) (bool, string) {
	f, err := os.CreateTemp(dir, ".sandbox-probe-")
	if err != nil {
		return false, err.Error()
	}
	name := f.Name()
	_ = f.Close()
	if err := os.Remove(name); err != nil {
		return false, err.Error()
	}
	return true, ""
}

func handleProbe(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "only GET is supported", http.StatusMethodNotAllowed)
		return
	}
	wd, err := os.Getwd()
	if err != nil {
		wd = "<error: " + err.Error() + ">"
	}
	resp := probeResponse{
		UID: os.Getuid(),
		GID: os.Getgid(),
		PID: os.Getpid(),
		Cwd: wd,
		Env: os.Environ(),
	}
	if _, err := os.Stat("/proc/self/status"); err == nil {
		resp.ProcSelfStatus = true
	}
	if resp.Env == nil {
		resp.Env = []string{}
	}
	writeJSON(w, resp)
}

func handleFS(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "only GET is supported", http.StatusMethodNotAllowed)
		return
	}
	resp := fsResponse{}
	resp.RootWritable, resp.RootError = writable("/")
	resp.TmpWritable, resp.TmpError = writable("/tmp")
	resp.VarWritable, resp.VarError = writable("/var")

	if f, err := os.Open("/proc/cpuinfo"); err != nil {
		resp.CpuInfoError = err.Error()
	} else {
		buf := make([]byte, 128)
		if _, err := f.Read(buf); err != nil {
			resp.CpuInfoError = err.Error()
		} else {
			resp.CpuInfoReadable = true
		}
		_ = f.Close()
	}

	// /proc should contain nothing but the bind-mounted cpuinfo: no host
	// processes are visible from inside the pid namespace.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		resp.ProcEntries = []string{"<error: " + err.Error() + ">"}
	} else {
		resp.ProcEntries = make([]string, 0, len(entries))
		for _, e := range entries {
			resp.ProcEntries = append(resp.ProcEntries, e.Name())
		}
	}
	writeJSON(w, resp)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Println("encoding response:", err)
	}
}

// handleWhoAmI returns the X-Sandstorm-* request headers the app received, as
// a JSON object keyed by header name. Those headers are not set by the app or
// by the browser: sandstorm-http-bridge derives them from the UserInfo the
// platform passes to newSession. A missing X-Sandstorm-User-Id therefore means
// the bundle is not running under the bridge, not that the platform failed.
func handleWhoAmI(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "only GET is supported", http.StatusMethodNotAllowed)
		return
	}
	headers := make(map[string]string)
	for name, values := range req.Header {
		if !strings.HasPrefix(http.CanonicalHeaderKey(name), "X-Sandstorm-") {
			continue
		}
		headers[http.CanonicalHeaderKey(name)] = strings.Join(values, ", ")
	}
	writeJSON(w, headers)
}

// handleAllocate allocates and touches the requested number of bytes, for
// TestMemoryLimitKillsGrain (M6-05a). Touching every page makes the kernel
// charge the memory to the grain's cgroup, so a limit below the request
// triggers the OOM killer.
func handleAllocate(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "only GET is supported", http.StatusMethodNotAllowed)
		return
	}
	n, err := strconv.ParseUint(req.URL.Query().Get("bytes"), 10, 64)
	if err != nil || n == 0 {
		http.Error(w, "bytes must be a positive integer", http.StatusBadRequest)
		return
	}
	buf := make([]byte, n)
	for i := 0; i < len(buf); i += 4096 {
		buf[i] = 1
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte("allocated"))
	// Keep the buffer alive until after the response is written.
	_ = buf
}

func main() {
	http.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		log.Println("Incoming request.")
		log.Println("method = ", req.Method)
		log.Printf("url = %q\n", req.URL)
		log.Println("Headers:")

		for k, vs := range req.Header {
			for _, v := range vs {
				log.Printf("%v: %v", k, v)
			}
		}

		w.Header().Set("X-Sandstorm-App-Custom-Header", "some value")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("Test!"))
	})
	http.HandleFunc("/sandbox-probe", handleProbe)
	http.HandleFunc("/sandbox-fs", handleFS)
	http.HandleFunc("/whoami", handleWhoAmI)
	http.HandleFunc("/allocate", handleAllocate)
	panic(http.ListenAndServe(":8000", nil)) //nolint:gosec // cmd/test-app is a debug app; no TLS or timeouts needed
}
