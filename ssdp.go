package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	ssdpGroup      = "239.255.255.250:1900"
	ssdpMaxAge     = 1800
	deviceType     = "urn:schemas-upnp-org:device:MediaServer:1"
	serverSoftware = "macOS/1.0 UPnP/1.0 MacDLNA/1.0"
)

// advertiser owns the SSDP socket. It answers M-SEARCH probes and periodically
// multicasts ssdp:alive so devices can find the server.
type advertiser struct {
	ip      net.IP
	port    int
	udn     string
	verbose bool

	conn   *net.UDPConn
	group  *net.UDPAddr
	bootID atomic.Uint32
	done   chan struct{}
	once   sync.Once
}

func (ad *advertiser) start() error {
	if ip4 := ad.ip.To4(); ip4 == nil {
		return fmt.Errorf("SSDP needs an IPv4 address")
	}

	var ifAddr [4]byte
	copy(ifAddr[:], ad.ip.To4())

	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var sockErr error
			if err := c.Control(func(fd uintptr) {
				if sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); sockErr != nil {
					return
				}
				if sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEPORT, 1); sockErr != nil {
					return
				}
				if sockErr = syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, ifAddr); sockErr != nil {
					return
				}
				mreq := &syscall.IPMreq{Multiaddr: [4]byte{239, 255, 255, 250}, Interface: ifAddr}
				sockErr = syscall.SetsockoptIPMreq(int(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, mreq)
			}); err != nil {
				return err
			}
			return sockErr
		},
	}

	pc, err := lc.ListenPacket(context.Background(), "udp4", "0.0.0.0:1900")
	if err != nil {
		return err
	}
	group, err := net.ResolveUDPAddr("udp4", ssdpGroup)
	if err != nil {
		pc.Close()
		return err
	}

	ad.conn = pc.(*net.UDPConn)
	ad.group = group
	ad.done = make(chan struct{})
	ad.bootID.Store(1)

	go ad.readLoop()
	go ad.aliveLoop()
	ad.notify(true)
	return nil
}

func (ad *advertiser) location() string {
	return fmt.Sprintf("http://%s:%d/rootDesc.xml", ad.ip.String(), ad.port)
}

func (ad *advertiser) readLoop() {
	buf := make([]byte, 64*1024)
	for {
		n, src, err := ad.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		st, ok := parseSearch(buf[:n])
		if !ok {
			continue
		}
		for _, match := range ad.matchST(st) {
			if _, err := ad.conn.WriteToUDP([]byte(ad.searchResponse(match)), src); err != nil && ad.verbose {
				log.Printf("ssdp reply: %v", err)
			}
		}
	}
}

func (ad *advertiser) matchST(st string) []string {
	s := strings.TrimSpace(st)
	lower := strings.ToLower(s)
	switch {
	case lower == "ssdp:all":
		return []string{"upnp:rootdevice", ad.udn, deviceType}
	case lower == "upnp:rootdevice":
		return []string{"upnp:rootdevice"}
	case lower == strings.ToLower(deviceType):
		return []string{deviceType}
	case lower == strings.ToLower(ad.udn):
		return []string{ad.udn}
	}
	return nil
}

func (ad *advertiser) searchResponse(st string) string {
	usn := ad.udn
	if !strings.EqualFold(st, ad.udn) {
		usn += "::" + st
	}
	return fmt.Sprintf(
		"HTTP/1.1 200 OK\r\n"+
			"CACHE-CONTROL: max-age=%d\r\n"+
			"DATE: %s\r\n"+
			"EXT:\r\n"+
			"LOCATION: %s\r\n"+
			"SERVER: %s\r\n"+
			"ST: %s\r\n"+
			"USN: %s\r\n"+
			"BOOTID.UPNP.ORG: %d\r\n"+
			"CONFIGID.UPNP.ORG: 1\r\n"+
			"Content-Length: 0\r\n\r\n",
		ssdpMaxAge, time.Now().UTC().Format(http.TimeFormat), ad.location(),
		serverSoftware, st, usn, ad.bootID.Load())
}

func (ad *advertiser) aliveLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			ad.notify(true)
		case <-ad.done:
			return
		}
	}
}

// notify sends alive or byebye messages for the root device, the device UUID,
// and the MediaServer device type.
func (ad *advertiser) notify(alive bool) {
	if ad.conn == nil {
		return
	}
	for _, nt := range []string{"upnp:rootdevice", ad.udn, deviceType} {
		if _, err := ad.conn.WriteToUDP([]byte(ad.notifyMessage(nt, alive)), ad.group); err != nil && ad.verbose {
			log.Printf("ssdp notify: %v", err)
		}
	}
}

func (ad *advertiser) notifyMessage(nt string, alive bool) string {
	usn := ad.udn
	if !strings.EqualFold(nt, ad.udn) {
		usn += "::" + nt
	}
	var b strings.Builder
	b.WriteString("NOTIFY * HTTP/1.1\r\n")
	b.WriteString("HOST: 239.255.255.250:1900\r\n")
	if alive {
		fmt.Fprintf(&b, "CACHE-CONTROL: max-age=%d\r\n", ssdpMaxAge)
		fmt.Fprintf(&b, "LOCATION: %s\r\n", ad.location())
		fmt.Fprintf(&b, "SERVER: %s\r\n", serverSoftware)
	}
	fmt.Fprintf(&b, "NT: %s\r\n", nt)
	if alive {
		b.WriteString("NTS: ssdp:alive\r\n")
	} else {
		b.WriteString("NTS: ssdp:byebye\r\n")
	}
	fmt.Fprintf(&b, "USN: %s\r\n", usn)
	fmt.Fprintf(&b, "BOOTID.UPNP.ORG: %d\r\n", ad.bootID.Load())
	b.WriteString("CONFIGID.UPNP.ORG: 1\r\n")
	b.WriteString("Content-Length: 0\r\n\r\n")
	return b.String()
}

// reannounce bumps the boot id and re-advertises after the library changes.
func (ad *advertiser) reannounce() {
	if ad.conn == nil {
		return
	}
	ad.bootID.Add(1)
	ad.notify(true)
}

func (ad *advertiser) stop() {
	ad.once.Do(func() {
		ad.notify(false)
		close(ad.done)
		if ad.conn != nil {
			_ = ad.conn.Close()
		}
	})
}

// parseSearch returns the ST header of a valid M-SEARCH request.
func parseSearch(packet []byte) (string, bool) {
	text := strings.ReplaceAll(string(packet), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || !strings.HasPrefix(strings.ToUpper(lines[0]), "M-SEARCH") {
		return "", false
	}
	var st, man string
	for _, line := range lines[1:] {
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:i]))
		value := strings.TrimSpace(line[i+1:])
		switch key {
		case "st":
			st = value
		case "man":
			man = value
		}
	}
	if st == "" || !strings.Contains(strings.ToLower(man), "ssdp:discover") {
		return "", false
	}
	return st, true
}
