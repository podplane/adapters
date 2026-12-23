// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Floci images, pinned by digest. They aren't covered by Dependabot, so
// update them by hand, waiting 7 days after a release.
const (
	flociAWSImage    = "docker.io/floci/floci:2.6.0@sha256:8e4febf54c41f18b68d7970e81143fea68ed5f50c54688fae0f23a122587a7b5"
	flociGoogleImage = "docker.io/floci/floci-gcp:0.14.0@sha256:30ebee6fd89537e7be300a2d0111549c6c8a8bae5a3284ec95397db700d1f760"
	flociAzureImage  = "docker.io/floci/floci-az:0.18.0@sha256:2fd1b14fb921e5039c81cb4faa1ae6d8c2cb4610c32ac1defc5f3cee8a394cfe"
)

// Credentials and region Floci's AWS emulator accepts. Any work.
const (
	AWSAccessKey = "test"
	AWSSecretKey = "test"
	AWSRegion    = "us-east-1"
)

// GoogleProject is the project Floci's Google Cloud emulator uses.
const GoogleProject = "floci-local"

// FlociAWS starts Floci's AWS emulator and returns its endpoint URL. It
// sets the AWS SDK's credential and region environment variables for t, so
// clients from config.LoadDefaultConfig work with it.
func FlociAWS(t *testing.T) (endpoint string) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", AWSAccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", AWSSecretKey)
	t.Setenv("AWS_REGION", AWSRegion)
	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)
	endpoint = "http://" + Container(t, flociAWSImage, 4566)
	waitHTTP(t, endpoint)
	return endpoint
}

// FlociGoogle starts Floci's Google Cloud emulator and returns its address
// as host:port. It serves Cloud Storage's JSON API over HTTP, and Secret
// Manager and Firestore over plaintext gRPC, on the same port.
func FlociGoogle(t *testing.T) (addr string) {
	t.Helper()
	addr = Container(t, flociGoogleImage, 4588)
	waitHTTP(t, "http://"+addr)
	return addr
}

// FlociAzure starts Floci's Azure emulator and returns its address as
// host:port. It serves Key Vault over HTTP at /devstoreaccount1-keyvault.
func FlociAzure(t *testing.T) (addr string) {
	t.Helper()
	addr = Container(t, flociAzureImage, 4577)
	waitHTTP(t, "http://"+addr)
	return addr
}

// waitHTTP waits until a server answers HTTP requests to url at all.
func waitHTTP(t *testing.T, url string) {
	t.Helper()
	WaitFor(t, time.Minute, func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	})
}

// S3 credentials SeaweedFS accepts.
const (
	S3AccessKey = "test"
	S3SecretKey = "test"
)

// Require skips t unless end-to-end tests are enabled with ADAPTERS_E2E=1.
func Require(t *testing.T) {
	t.Helper()
	if os.Getenv("ADAPTERS_E2E") != "1" {
		t.Skip("set ADAPTERS_E2E=1 to run end-to-end tests")
	}
}

// SeaweedFS starts a SeaweedFS server and returns its S3 endpoint, which
// accepts S3AccessKey and S3SecretKey.
func SeaweedFS(t *testing.T) (endpoint string) {
	t.Helper()
	weed := lookPath(t, "weed")
	ports := freePorts(t, 8)
	master, masterGRPC, volume, volumeGRPC, filer, filerGRPC, s3, s3GRPC := ports[0], ports[1], ports[2], ports[3], ports[4], ports[5], ports[6], ports[7]

	dir := t.TempDir()
	identities := fmt.Sprintf(`{"identities":[{"name":"test","credentials":[{"accessKey":%q,"secretKey":%q}],"actions":["Admin","Read","List","Tagging","Write"]}]}`, S3AccessKey, S3SecretKey)
	if err := os.WriteFile(filepath.Join(dir, "s3.json"), []byte(identities), 0o600); err != nil {
		t.Fatal(err)
	}
	p := strconv.Itoa
	exited := start(t, weed, "server", "-dir="+dir, "-ip=127.0.0.1", "-ip.bind=127.0.0.1",
		"-master.port="+p(master), "-master.port.grpc="+p(masterGRPC), "-master.volumeSizeLimitMB=64",
		"-volume.port="+p(volume), "-volume.port.grpc="+p(volumeGRPC), "-volume.max=50",
		"-filer", "-filer.port="+p(filer), "-filer.port.grpc="+p(filerGRPC),
		"-s3", "-s3.port="+p(s3), "-s3.port.grpc="+p(s3GRPC), "-s3.config="+filepath.Join(dir, "s3.json"),
		"-s3.port.iceberg=0", "-s3.port.lance=0", "-s3.iam=false",
	)
	t.Cleanup(func() {
		// SeaweedFS also listens on unix sockets named after its ports.
		for _, name := range []string{
			"master-grpc-" + p(masterGRPC), "volume-grpc-" + p(volumeGRPC),
			"filer-" + p(filer), "filer-grpc-" + p(filerGRPC),
			"s3-" + p(s3), "s3-grpc-" + p(s3GRPC),
		} {
			_ = os.Remove(filepath.Join(os.TempDir(), "seaweedfs-"+name+".sock"))
			_ = os.Remove("/tmp/seaweedfs-" + name + ".sock")
		}
	})
	endpoint = fmt.Sprintf("http://127.0.0.1:%d", s3)
	// Writes fail until the volume server registers with the master, which
	// can happen after the filer and S3 gateway are up.
	waitFor(t, time.Minute, exited, func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/dir/status", master), nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		var status struct{ Topology struct{ Free int } }
		if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
			return err
		}
		if status.Topology.Free == 0 {
			return errors.New("no volume server has free volumes")
		}
		return nil
	})
	// The S3 port opens before the filer behind it is ready, so callers
	// still wait for their first request to succeed.
	waitFor(t, time.Minute, exited, func(ctx context.Context) error {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", s3))
		if err == nil {
			_ = conn.Close()
		}
		return err
	})
	return endpoint
}

// OpenBao starts an OpenBao dev server, which mounts a KV version 2 engine
// at secret/, and returns its address and root token.
func OpenBao(t *testing.T) (address, token string) {
	t.Helper()
	bao := lookPath(t, "bao")
	port := freePorts(t, 1)[0]
	token = rand.Text()
	exited := start(t, bao, "server", "-dev", "-dev-root-token-id="+token, "-dev-listen-address=127.0.0.1:"+strconv.Itoa(port), "-dev-no-store-token")
	address = fmt.Sprintf("http://127.0.0.1:%d", port)
	waitFor(t, 30*time.Second, exited, func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"/v1/sys/health", nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("health check returned %s", resp.Status)
		}
		return nil
	})
	return address, token
}

// Container runs image with Docker or Podman, publishing its port on a free
// loopback port, and returns that address as host:port. Callers wait for
// the server inside to be ready.
func Container(t *testing.T, image string, port int) (addr string) {
	t.Helper()
	runtime := containerRuntime(t)
	out := command(t, runtime, "run", "--detach", "--rm", "--publish", "127.0.0.1::"+strconv.Itoa(port), image)
	id := strings.TrimSpace(out)
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command(runtime, "logs", "--tail", "50", id).CombinedOutput()
			t.Logf("last lines of %s's log:\n%s", image, logs)
		}
		_ = exec.Command(runtime, "rm", "--force", id).Run()
	})
	// docker port prints a line per address, such as 127.0.0.1:55001.
	published := command(t, runtime, "port", id, strconv.Itoa(port)+"/tcp")
	addr = strings.TrimSpace(strings.SplitN(published, "\n", 2)[0])
	if _, _, err := net.SplitHostPort(addr); err != nil {
		t.Fatalf("parsing %s's published address %q: %v", image, published, err)
	}
	return addr
}

// WaitFor calls ready until it succeeds, failing t if it hasn't within
// timeout.
func WaitFor(t *testing.T, timeout time.Duration, ready func(ctx context.Context) error) {
	t.Helper()
	waitFor(t, timeout, nil, ready)
}

// waitFor is WaitFor that gives up early once exited is closed.
func waitFor(t *testing.T, timeout time.Duration, exited <-chan struct{}, ready func(ctx context.Context) error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err := ready(ctx)
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("not ready after %s: %v", timeout, err)
		}
		select {
		case <-exited:
			t.Fatalf("server exited before it was ready: %v", err)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// start runs a server process until t ends, logging to a file that t logs
// the end of if it fails. The returned channel is closed if it exits.
func start(t *testing.T, name string, args ...string) (exited <-chan struct{}) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), filepath.Base(name)+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting %s: %v", name, err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("last lines of %s's log:\n%s", filepath.Base(name), tail(logPath, 50))
		}
	})
	return done
}

// containerRuntime returns docker or podman, whichever works.
func containerRuntime(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"docker", "podman"} {
		if path, err := exec.LookPath(name); err == nil && exec.Command(path, "info").Run() == nil {
			return path
		}
	}
	t.Fatal("neither docker nor podman is running; start one to run the Floci emulators")
	return ""
}

// lookPath finds a tool on PATH, failing t with a hint if it's missing.
func lookPath(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("%s not found on PATH; run make setup, which installs it with mise", name)
	}
	return path
}

// command runs a command and returns its output, failing t if it fails.
func command(t *testing.T, name string, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\n%s", filepath.Base(name), strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String()
}

// freePorts returns n free loopback TCP ports.
func freePorts(t *testing.T, n int) []int {
	t.Helper()
	ports := make([]int, 0, n)
	var listeners []net.Listener
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	// Hold every listener until all are chosen, so none repeat.
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, l)
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports
}

// tail returns the last n lines of a file.
func tail(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
