//go:build signinlive

package signinconformance

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Every process the harness starts, and what those start in turn, carries
// ownerVar in its environment: "<pid>-<start time>" of the test binary. That is
// how the harness finds its own processes, and only those: other Claude Code,
// Studio and gateway processes on the machine do not have it.
//
// A test stops its processes itself (t.Cleanup). That does not run when the
// test binary times out, is interrupted or is killed, so a second process, the
// reaper, waits for the binary's end, however it comes, and then stops what is
// left and removes the temporary files.
const (
	ownerVar  = "SIGNIN_CONFORMANCE_OWNER"
	reaperVar = "SIGNIN_CONFORMANCE_REAP" // set for the reaper only: the owner it reaps for
	rootVar   = "SIGNIN_CONFORMANCE_ROOT" // the reaper's: the folder to remove
	victimVar = "SIGNIN_CONFORMANCE_VICTIM"
)

var (
	owner   string // this run's value of ownerVar
	tmpRoot string // this run's temporary files; the reaper removes it

	// reaperPipe ends with this process. Never closed, and kept here so that
	// the garbage collector does not close it.
	reaperPipe io.WriteCloser
)

func TestMain(m *testing.M) {
	if o := os.Getenv(reaperVar); o != "" {
		signal.Ignore(syscall.SIGPIPE)       // nobody may be left to read what it logs
		_, _ = io.Copy(io.Discard, os.Stdin) // ends with the test binary
		stopOwned(func(v string) bool { return v == o })
		_ = os.RemoveAll(os.Getenv(rootVar))
		removeNetworks(func(v string) bool { return v == o })
		return
	}
	if err := startReaper(); err != nil {
		fmt.Fprintln(os.Stderr, "signinconformance:", err)
		os.Exit(1)
	}
	// Left by an earlier run whose reaper was killed too.
	if n := stopOwned(ownerGone); n > 0 {
		fmt.Printf("signinconformance: stopped %d processes an earlier run left behind\n", n)
	}
	removeNetworks(ownerGone)
	os.Exit(m.Run())
}

func startReaper() error {
	started, err := startTime(os.Getpid())
	if err != nil {
		return fmt.Errorf("the harness needs Linux's /proc to clean up after itself: %w", err)
	}
	owner = fmt.Sprintf("%d-%s", os.Getpid(), started)
	if tmpRoot, err = os.MkdirTemp("", "signin-"); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self)
	cmd.Env = append(dockerEnv(), reaperVar+"="+owner, rootVar+"="+tmpRoot)
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // Ctrl-C does not reach it
	if reaperPipe, err = cmd.StdinPipe(); err != nil {
		return err
	}
	return cmd.Start()
}

// dockerEnv is what the docker command needs to find the same daemon as here.
func dockerEnv() []string {
	e := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "DOCKER_") {
			e = append(e, kv)
		}
	}
	return e
}

// removeNetworks removes the Docker networks whose owner, which they carry as
// a label, matches. A network goes only after its containers.
func removeNetworks(match func(owner string) bool) {
	if _, err := exec.LookPath("docker"); err != nil {
		return // then there are none: not every test needs Docker
	}
	var stderr bytes.Buffer
	ls := exec.Command("docker", "network", "ls", "--filter", "label="+ownerVar,
		"--format", `{{.ID}} {{.Label "`+ownerVar+`"}}`)
	ls.Stderr = &stderr
	out, err := ls.Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "signinconformance: networks not cleaned up: docker network ls: %v: %s\n", err, bytes.TrimSpace(stderr.Bytes()))
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		id, owner, _ := strings.Cut(line, " ")
		if owner == "" || !match(owner) {
			continue
		}
		for range 20 {
			if out, err = exec.Command("docker", "network", "rm", id).CombinedOutput(); err == nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "signinconformance: network %s is left: %v: %s\n", id, err, bytes.TrimSpace(out))
		}
	}
}

// ownerEnv marks a process as this run's.
func ownerEnv() string { return ownerVar + "=" + owner }

// startTime is when a running process started, in clock ticks since boot.
func startTime(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	// The second field is the name in brackets and may hold spaces.
	fields := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" {
		return "", fmt.Errorf("process %d has ended", pid)
	}
	return fields[19], nil
}

func ownerGone(v string) bool {
	pid, started, _ := strings.Cut(v, "-")
	n, err := strconv.Atoi(pid)
	if err != nil {
		return false
	}
	now, err := startTime(n)
	return err != nil || now != started
}

// owned is the running processes whose owner matches.
func owned(match func(owner string) bool) []int {
	var pids []int
	files, _ := filepath.Glob("/proc/[0-9]*/environ")
	for _, f := range files {
		b, err := os.ReadFile(f) // only our own user's can be read
		if err != nil {
			continue
		}
		for _, kv := range strings.Split(string(b), "\x00") {
			if v, ok := strings.CutPrefix(kv, ownerVar+"="); ok && match(v) {
				pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(f)))
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids
}

// stopOwned stops the processes whose owner matches, by force after 10 s, and
// returns how many there were.
func stopOwned(match func(owner string) bool) int {
	first := owned(match)
	sig := syscall.SIGTERM
	for start := time.Now(); time.Since(start) < 15*time.Second; time.Sleep(100 * time.Millisecond) {
		left := owned(match)
		if len(left) == 0 {
			break
		}
		if time.Since(start) > 10*time.Second {
			sig = syscall.SIGKILL
		}
		for _, pid := range left {
			_ = syscall.Kill(pid, sig)
		}
	}
	return len(first)
}

// TestReaper kills a test binary outright and expects its processes and files
// to go, a detached one that ignores SIGHUP included, and a process of someone
// else's to stay.
func TestReaper(t *testing.T) {
	if out := os.Getenv(victimVar); out != "" {
		require.NoError(t, os.WriteFile(filepath.Join(tmpRoot, "secret"), nil, 0o600))
		cmd := exec.Command("/bin/sh", "-c", "setsid nohup sleep 300 >/dev/null 2>&1 & exec sleep 300")
		cmd.Env = []string{"PATH=/usr/bin:/bin", ownerEnv()}
		require.NoError(t, cmd.Start())
		require.Eventually(t, func() bool { return len(owned(func(v string) bool { return v == owner })) >= 2 }, 5*time.Second, 10*time.Millisecond)
		require.NoError(t, os.WriteFile(out+".tmp", []byte(owner+" "+tmpRoot), 0o600))
		require.NoError(t, os.Rename(out+".tmp", out))
		runtime.GC()
		time.Sleep(time.Minute)
		return
	}
	bystander := exec.Command("/bin/sleep", "300")
	require.NoError(t, bystander.Start())
	defer func() { _ = bystander.Process.Kill(); _ = bystander.Wait() }()

	self, err := os.Executable()
	require.NoError(t, err)
	out := filepath.Join(t.TempDir(), "victim")
	victim := exec.Command(self, "-test.run=^TestReaper$")
	victim.Env = append(dockerEnv(), "TMPDIR="+tmpRoot, victimVar+"="+out)
	require.NoError(t, victim.Start())
	var info []byte
	require.Eventually(t, func() bool { info, err = os.ReadFile(out); return err == nil }, 10*time.Second, 20*time.Millisecond)
	who, root, _ := strings.Cut(string(info), " ")
	mine := func(v string) bool { return v == who }
	time.Sleep(time.Second)
	require.Len(t, owned(mine), 2, "nothing is stopped while the test binary runs")

	require.NoError(t, victim.Process.Kill())
	_ = victim.Wait()
	require.Eventually(t, func() bool {
		_, err := os.Stat(root)
		return len(owned(mine)) == 0 && os.IsNotExist(err)
	}, 15*time.Second, 50*time.Millisecond, "processes or files are left")
	require.NoError(t, bystander.Process.Signal(syscall.Signal(0)))
}
