// macdlna is a small, dependency-free DLNA/UPnP media server for macOS.
// It serves one chosen folder over HTTP, advertises itself with SSDP, and
// exposes a ContentDirectory so DLNA clients can browse and play files.
package main

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	appName    = "MacDLNA"
	appVersion = "1.0"
)

type app struct {
	name      string
	udn       string
	lib       *library
	ssdp      *advertiser
	server    *http.Server
	baseURL   string
	stateDir  string
	verbose   bool
	appMode   bool
	parentPID int

	scanMu sync.Mutex // serializes scans
	saveMu sync.Mutex // serializes state writes
	errMu  sync.RWMutex
	errMsg string
}

type state struct {
	UUID   string `json:"uuid"`
	Folder string `json:"folder"`
}

func main() {
	folderFlag := flag.String("folder", "", "folder to share (default: last used folder)")
	portFlag := flag.Int("port", 8898, "TCP port for media and the web UI")
	ipFlag := flag.String("ip", "", "LAN IP address to advertise (default: auto-detect)")
	nameFlag := flag.String("name", "", "name shown to DLNA clients")
	noOpen := flag.Bool("no-open", false, "do not open the web UI in a browser")
	verbose := flag.Bool("v", false, "verbose logging")
	flag.Parse()

	if *portFlag < 1 || *portFlag > 65535 {
		log.Fatalf("invalid port %d", *portFlag)
	}

	log.SetFlags(log.Ltime)
	stateDir := stateDirectory()
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		log.Fatalf("cannot create settings folder: %v", err)
	}
	saved := loadState(stateDir)

	name := strings.TrimSpace(*nameFlag)
	if name == "" {
		name = defaultName()
	}

	lanIP, err := chooseLANIP(*ipFlag)
	if err != nil {
		log.Fatalf("%v", err)
	}

	udn := saved.UUID
	if udn == "" {
		udn = newUUID()
		saved.UUID = udn
		if err := saveState(stateDir, saved); err != nil {
			log.Printf("warning: cannot save settings: %v", err)
		}
	}

	uiURL := fmt.Sprintf("http://127.0.0.1:%d/", *portFlag)

	ln, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", *portFlag))
	if err != nil {
		if existingServer(*portFlag) {
			log.Printf("%s is already running at %s", appName, uiURL)
			if !*noOpen {
				openBrowser(uiURL)
			}
			return
		}
		log.Fatalf("cannot listen on port %d: %v (choose another with -port)", *portFlag, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	uiURL = fmt.Sprintf("http://127.0.0.1:%d/", port)

	parentPID, _ := strconv.Atoi(os.Getenv("MACDLNA_APP_PID"))
	a := &app{
		name:      name,
		udn:       udn,
		lib:       newLibrary(),
		stateDir:  stateDir,
		verbose:   *verbose,
		appMode:   os.Getenv("MACDLNA_APP") == "1",
		parentPID: parentPID,
	}
	a.baseURL = fmt.Sprintf("http://%s:%d", lanIP, port)

	a.server = &http.Server{
		Handler:           a.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Printf("%s %s", appName, appVersion)
		log.Printf("DLNA:     %s/rootDesc.xml", a.baseURL)
		log.Printf("web UI:   %s", uiURL)
		if !*noOpen {
			openBrowser(uiURL)
		}
		serveErr <- a.server.Serve(ln)
	}()

	ad := &advertiser{
		ip:      lanIP,
		port:    port,
		udn:     udn,
		verbose: *verbose,
	}
	if err := ad.start(); err != nil {
		log.Printf("warning: SSDP discovery unavailable: %v", err)
	} else {
		a.ssdp = ad
	}

	folder := strings.TrimSpace(*folderFlag)
	persist := folder != ""
	if folder == "" {
		folder = saved.Folder
	}
	if folder != "" {
		if err := a.setFolder(folder, persist); err != nil {
			log.Printf("warning: %v", err)
		}
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sigCh:
		log.Println("shutting down")
		a.quit()
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("server stopped: %v", err)
			a.quit()
		}
	}
}

// setFolder validates path, rescans the library, optionally stores it, and
// re-announces the server so clients pick up the change.
func (a *app) setFolder(path string, persist bool) error {
	a.scanMu.Lock()
	defer a.scanMu.Unlock()

	abs, err := normalizeFolder(path)
	if err != nil {
		a.setErrorMessage(err.Error())
		return err
	}
	c, err := a.lib.Rescan(abs)
	if err != nil {
		a.setErrorMessage(err.Error())
		return err
	}
	a.setErrorMessage("")

	if persist {
		a.saveMu.Lock()
		err = saveState(a.stateDir, state{UUID: a.udn, Folder: abs})
		a.saveMu.Unlock()
		if err != nil {
			log.Printf("warning: cannot save settings: %v", err)
		}
	}

	log.Printf("sharing %s (%d folders, %d videos, %d audio, %d images)",
		abs, c.Folders, c.Videos, c.Audio, c.Images)
	if a.ssdp != nil {
		a.ssdp.reannounce()
	}
	return nil
}

func (a *app) refresh() error {
	folder := a.lib.Folder()
	if folder == "" {
		err := errors.New("choose a folder first")
		a.setErrorMessage(err.Error())
		return err
	}
	return a.setFolder(folder, false)
}

func (a *app) quit() {
	if a.ssdp != nil {
		a.ssdp.stop()
	}
	if a.server != nil {
		_ = a.server.Close()
	}
}

// quitFromUI stops the server. When launched from MacDLNA.app it also dismisses
// the launcher, so no stale Dock icon is left behind.
func (a *app) quitFromUI() {
	if a.parentPID > 0 && a.parentPID != os.Getpid() {
		_ = syscall.Kill(a.parentPID, syscall.SIGTERM)
	}
	a.quit()
}

func (a *app) setErrorMessage(msg string) {
	a.errMu.Lock()
	a.errMsg = msg
	a.errMu.Unlock()
}

func (a *app) errorMessage() string {
	a.errMu.RLock()
	defer a.errMu.RUnlock()
	return a.errMsg
}

func stateDirectory() string {
	base, err := os.UserConfigDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "macdlna")
	}
	return filepath.Join(base, "macdlna")
}

func loadState(dir string) state {
	var s state
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err == nil {
		_ = json.Unmarshal(data, &s)
	}
	return s
}

func saveState(dir string, s state) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "state.json.tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "state.json"))
}

// normalizeFolder expands ~, makes the path absolute, and checks that it is a
// readable directory.
func normalizeFolder(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("no folder selected")
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("cannot open %s: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", abs)
	}
	return abs, nil
}

func defaultName() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "Mac"
	}
	host = strings.TrimSuffix(host, ".local")
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	return host + " Media"
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixNano()))
		binary.BigEndian.PutUint64(b[8:], uint64(os.Getpid()))
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("uuid:%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// chooseLANIP picks the address other devices on the LAN can reach. It prefers
// the interface carrying the default route and ignores VPN/tunnel interfaces.
func chooseLANIP(override string) (net.IP, error) {
	if strings.TrimSpace(override) != "" {
		ip := net.ParseIP(strings.TrimSpace(override)).To4()
		if ip == nil {
			return nil, fmt.Errorf("invalid -ip address %q", override)
		}
		return ip, nil
	}

	defaultIP := defaultRouteIP()
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("cannot list network interfaces: %w", err)
	}

	type candidate struct {
		ip    net.IP
		iface string
		score int
	}
	var best *candidate

	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		if ifi.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		name := strings.ToLower(ifi.Name)
		switch {
		case strings.HasPrefix(name, "utun"), strings.HasPrefix(name, "awdl"),
			strings.HasPrefix(name, "llw"), strings.HasPrefix(name, "ap"),
			strings.HasPrefix(name, "bridge"), strings.HasPrefix(name, "gif"),
			strings.HasPrefix(name, "stf"):
			continue
		}

		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			score := 0
			if strings.HasPrefix(name, "en") {
				score += 20
			}
			if name == "en0" {
				score += 10
			}
			if ifi.Flags&net.FlagMulticast != 0 {
				score += 2
			}
			if defaultIP != nil && defaultIP.Equal(ip4) {
				score += 30
			}
			if best == nil || score > best.score {
				best = &candidate{ip: ip4, iface: ifi.Name, score: score}
			}
		}
	}

	if best == nil {
		return nil, errors.New("no LAN address found; connect to Wi-Fi/Ethernet or pass -ip")
	}
	if best.score < 15 {
		log.Printf("warning: advertising on %s (%s); other devices may not reach it", best.ip, best.iface)
	}
	return best.ip, nil
}

func defaultRouteIP() net.IP {
	c, err := net.Dial("udp4", "8.8.8.8:53")
	if err != nil {
		return nil
	}
	defer c.Close()
	if ua, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return ua.IP.To4()
	}
	return nil
}

func openBrowser(url string) {
	if err := exec.Command("open", url).Start(); err != nil {
		log.Printf("could not open browser (%v) - open %s", err, url)
	}
}

func existingServer(port int) bool {
	client := http.Client{Timeout: 800 * time.Millisecond}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/status", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var s status
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return false
	}
	return s.App == appName
}
