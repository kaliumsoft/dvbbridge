package main

// Minimal SSDP responder so Plex can discover the bridge (as Antennas does).

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

var ssdpAddr = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}

func (a *App) ssdpTypes() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return []string{"upnp:rootdevice", "urn:schemas-upnp-org:device:MediaServer:1", "uuid:" + a.state.DeviceID}
}

func (a *App) ssdpMessage(head, ntKey, nt, nts string) []byte {
	usn := "uuid:" + a.state.DeviceID
	if !strings.HasPrefix(nt, "uuid:") {
		usn += "::" + nt
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\r\nCACHE-CONTROL: max-age=1800\r\nLOCATION: %s/device.xml\r\nSERVER: Linux/1.0 UPnP/1.0 dvbbridge/1.0\r\n%s: %s\r\nUSN: %s\r\n", head, a.base, ntKey, nt, usn)
	if nts != "" {
		fmt.Fprintf(&b, "NTS: %s\r\nHOST: 239.255.255.250:1900\r\n", nts)
	} else {
		b.WriteString("EXT:\r\n")
	}
	b.WriteString("\r\n")
	return b.Bytes()
}

func (a *App) runSSDP(ctx context.Context) {
	conn, err := net.ListenMulticastUDP("udp4", nil, ssdpAddr)
	if err != nil {
		log.Printf("ssdp disabled: %v", err)
		return
	}
	context.AfterFunc(ctx, func() { conn.Close() })
	notify := func(nts string) {
		for _, nt := range a.ssdpTypes() {
			conn.WriteToUDP(a.ssdpMessage("NOTIFY * HTTP/1.1", "NT", nt, nts), ssdpAddr)
		}
	}
	go func() {
		notify("ssdp:alive")
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				notify("ssdp:alive")
			}
		}
	}()
	buf := make([]byte, 2048)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		req, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(buf[:n])))
		if err != nil || req.Method != "M-SEARCH" {
			continue
		}
		st := req.Header.Get("ST")
		for _, t := range a.ssdpTypes() {
			if st == "ssdp:all" || st == t {
				conn.WriteToUDP(a.ssdpMessage("HTTP/1.1 200 OK", "ST", t, ""), from)
			}
		}
	}
}
