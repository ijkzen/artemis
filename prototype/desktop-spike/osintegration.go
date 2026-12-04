package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/url"
	"strings"
)

// pairLink is the one deep-link form v1 handles:
// artemis://pair?v=1&endpoint=...&code=......&fp=<64 hex>&pv=1.0.0
type pairLink struct {
	Scheme      string
	Endpoint    string
	Code        string
	Fingerprint string
	Protocol    string
}

// parsePairLink validates a pairing link before any network call: scheme,
// version, endpoint scheme (https, or http only for loopback), a 6-digit
// code, and a 64-hex fingerprint. The link never pairs by itself.
func parsePairLink(raw string) (*pairLink, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "artemis" && u.Scheme != "artemis-dev" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Host != "pair" {
		return nil, fmt.Errorf("unsupported link host %q", u.Host)
	}
	q := u.Query()
	if q.Get("v") != "1" {
		return nil, fmt.Errorf("unsupported link version %q", q.Get("v"))
	}
	ep := q.Get("endpoint")
	pu, err := url.Parse(ep)
	if err != nil || pu.Host == "" {
		return nil, errors.New("endpoint is not a URL")
	}
	if pu.Scheme != "https" && !(pu.Scheme == "http" && isLoopback(pu.Hostname())) {
		return nil, fmt.Errorf("endpoint must be https (or loopback http): %q", ep)
	}
	code := q.Get("code")
	if len(code) != 6 || !digits(code) {
		return nil, fmt.Errorf("code is not 6 digits: %q", code)
	}
	fp := q.Get("fp")
	if len(fp) != 64 || !hex(fp) {
		return nil, errors.New("fingerprint is not 64 hex characters")
	}
	return &pairLink{Scheme: u.Scheme, Endpoint: ep, Code: code, Fingerprint: fp, Protocol: q.Get("pv")}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func hex(s string) bool {
	for _, r := range strings.ToLower(s) {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// trayIcon draws a 32×32 template icon: a black rounded square with a
// transparent notch, so macOS can tint it for the menu bar.
func trayIcon() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	black := color.RGBA{A: 255}
	for y := 2; y < 30; y++ {
		for x := 2; x < 30; x++ {
			dx, dy := x-16, y-16
			if dx*dx+dy*dy > 13*13 {
				continue
			}
			if y >= 13 && y <= 18 && x >= 8 && x <= 24 {
				continue // a horizontal slot, so the mark reads as an A
			}
			img.SetRGBA(x, y, black)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}
