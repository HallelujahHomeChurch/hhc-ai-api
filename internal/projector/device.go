// Package projector implements the bounded church projector device contract.
package projector

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	Status   = "projector_get_status"
	PowerOn  = "projector_power_on"
	PowerOff = "projector_power_off"
	Input    = "projector_set_input"
	Mute     = "projector_set_mute"
)

var ErrDevice = errors.New("projector unavailable or response invalid")
var ErrArgs = errors.New("invalid projector operation")

type Device struct {
	IP    string `json:"ip"`
	MAC   string `json:"mac"`
	Model string `json:"model"`
}

type Args struct {
	Target string `json:"target"`
	Input  string `json:"input,omitempty"`
	Mute   string `json:"mute,omitempty"`
}

type Result struct {
	Target     string    `json:"target"`
	Power      string    `json:"power"`
	Input      string    `json:"input,omitempty"`
	Inputs     []string  `json:"inputs,omitempty"`
	Mute       string    `json:"mute,omitempty"`
	ObservedAt time.Time `json:"observed_at"`
	Outcome    string    `json:"outcome"`
}

// A write is only sent once. Ambiguous network outcomes are returned to the caller.
type Controller struct {
	devices  map[string]Device
	locks    map[string]*sync.Mutex
	dial     func(context.Context, string, string) (net.Conn, error)
	neighbor func(context.Context, string, string) bool
}

func New(devices map[string]Device) (*Controller, error) {
	if len(devices) != 2 {
		return nil, ErrArgs
	}
	c := &Controller{devices: map[string]Device{}, locks: map[string]*sync.Mutex{}, dial: (&net.Dialer{Timeout: 4 * time.Second}).DialContext, neighbor: matchNeighbor}
	seenIP := map[string]bool{}
	seenMAC := map[string]bool{}
	for name, d := range devices {
		ip, err := netip.ParseAddr(d.IP)
		mac, macErr := net.ParseMAC(d.MAC)
		if !ValidTarget(name) || err != nil || !ip.Is4() || !ip.IsPrivate() || ip.String() != d.IP || macErr != nil || len(mac) != 6 || seenIP[d.IP] || seenMAC[mac.String()] || d.Model != "EPSON L200SW" && d.Model != "EPSON L635SU/L630SU" {
			return nil, ErrArgs
		}
		seenIP[d.IP] = true
		seenMAC[mac.String()] = true
		d.MAC = mac.String()
		c.devices[name] = d
		c.locks[name] = &sync.Mutex{}
	}
	if c.devices["left"].Model != "EPSON L200SW" || c.devices["center"].Model != "EPSON L635SU/L630SU" {
		return nil, ErrArgs
	}
	return c, nil
}

func ValidTarget(target string) bool { return target == "left" || target == "center" }
func ValidInput(input string) bool {
	return len(input) == 2 && input[0] >= '1' && input[0] <= '6' && (input[1] >= '1' && input[1] <= '9' || input[1] >= 'A' && input[1] <= 'Z')
}
func ValidArgs(tool string, a Args) bool {
	if !ValidTarget(a.Target) {
		return false
	}
	switch tool {
	case Status, PowerOn, PowerOff:
		return a.Input == "" && a.Mute == ""
	case Input:
		return ValidInput(a.Input) && a.Mute == ""
	case Mute:
		return a.Input == "" && (a.Mute == "on" || a.Mute == "off")
	default:
		return false
	}
}

func matchNeighbor(ctx context.Context, ip, mac string) bool {
	out, err := exec.CommandContext(ctx, "/usr/bin/ip", "neigh", "show", ip).Output()
	if err != nil || len(out) > 2048 {
		return false
	}
	fields := strings.Fields(strings.ToLower(string(out)))
	for i, field := range fields {
		if field == "lladdr" && i+1 < len(fields) && fields[i+1] == mac {
			return true
		}
	}
	return false
}

type connection struct {
	net.Conn
	reader *bufio.Reader
}

func (p connection) line() (string, error) {
	line, err := p.reader.ReadSlice('\r')
	if err != nil {
		return "", ErrDevice
	}
	return strings.TrimSuffix(string(line), "\r"), nil
}
func (p connection) query(command, arg string) (string, error) {
	if _, err := p.Write([]byte("%1" + command + " " + arg + "\r")); err != nil {
		return "", ErrDevice
	}
	line, err := p.line()
	prefix := "%1" + command + "="
	if err != nil || !strings.HasPrefix(line, prefix) {
		return "", ErrDevice
	}
	return strings.TrimPrefix(line, prefix), nil
}

func (c *Controller) connect(ctx context.Context, d Device) (connection, error) {
	conn, err := c.dial(ctx, "tcp", net.JoinHostPort(d.IP, "4352"))
	if err != nil {
		return connection{}, ErrDevice
	}
	p := connection{conn, bufio.NewReaderSize(conn, 512)}
	deadline := time.Now().Add(8 * time.Second)
	if t, ok := ctx.Deadline(); ok && t.Before(deadline) {
		deadline = t
	}
	if p.SetDeadline(deadline) != nil {
		p.Close()
		return connection{}, ErrDevice
	}
	greeting, err := p.line()
	if err != nil || greeting != "PJLINK 0" || !c.neighbor(ctx, d.IP, d.MAC) {
		p.Close()
		return connection{}, ErrDevice
	}
	brand, e1 := p.query("INF1", "?")
	model, e2 := p.query("INF2", "?")
	if e1 != nil || e2 != nil || brand != "EPSON" || model != d.Model {
		p.Close()
		return connection{}, ErrDevice
	}
	return p, nil
}

func powerLabel(value string) string {
	switch value {
	case "0":
		return "standby"
	case "1":
		return "on"
	case "2":
		return "cooling"
	case "3":
		return "warming"
	default:
		return "unknown"
	}
}

func (p connection) status(target string) (Result, error) {
	r := Result{Target: target, Power: "unknown", Outcome: "unknown", ObservedAt: time.Now().UTC()}
	power, err := p.query("POWR", "?")
	if err != nil {
		return r, err
	}
	r.Power = powerLabel(power)
	if r.Power == "unknown" {
		return r, ErrDevice
	}
	inputs, err := p.query("INST", "?")
	if err != nil {
		return r, err
	}
	for _, input := range strings.Fields(inputs) {
		if !ValidInput(input) {
			return r, ErrDevice
		}
		r.Inputs = append(r.Inputs, input)
	}
	if len(r.Inputs) == 0 || len(r.Inputs) > 32 {
		return r, ErrDevice
	}
	if r.Power == "on" {
		input, e1 := p.query("INPT", "?")
		mute, e2 := p.query("AVMT", "?")
		if e1 != nil || e2 != nil || !slices.Contains(r.Inputs, input) || !slices.Contains([]string{"11", "21", "30", "31"}, mute) {
			return r, ErrDevice
		}
		r.Input = input
		r.Mute = mute
	}
	r.Outcome = "observed"
	return r, nil
}

func StateKey(r Result) string {
	return strings.Join([]string{r.Power, r.Input, r.Mute, strings.Join(r.Inputs, ",")}, "\n")
}

func (c *Controller) Run(ctx context.Context, tool string, a Args, expected string) (Result, error) {
	r := Result{Target: a.Target, Power: "unknown", Outcome: "unknown", ObservedAt: time.Now().UTC()}
	if !ValidArgs(tool, a) {
		return r, ErrArgs
	}
	lock := c.locks[a.Target]
	if lock == nil || !lock.TryLock() {
		return r, ErrDevice
	}
	defer lock.Unlock()
	p, err := c.connect(ctx, c.devices[a.Target])
	if err != nil {
		return r, err
	}
	defer p.Close()
	r, err = p.status(a.Target)
	if err != nil || tool == Status {
		return r, err
	}
	if expected == "" || StateKey(r) != expected || ctx.Err() != nil {
		return r, ErrDevice
	}
	command, value := "", ""
	switch tool {
	case PowerOn:
		if r.Power == "on" {
			return r, nil
		}
		if r.Power != "standby" {
			return r, ErrDevice
		}
		command, value = "POWR", "1"
	case PowerOff:
		if r.Power == "standby" {
			return r, nil
		}
		if r.Power != "on" {
			return r, ErrDevice
		}
		command, value = "POWR", "0"
	case Input:
		if r.Power != "on" || r.Mute != "30" || !slices.Contains(r.Inputs, a.Input) {
			return r, ErrArgs
		}
		if r.Input == a.Input {
			return r, nil
		}
		command, value = "INPT", a.Input
	case Mute:
		if r.Power != "on" {
			return r, ErrDevice
		}
		command, value = "AVMT", "30"
		if a.Mute == "on" {
			value = "31"
		}
		if value == r.Mute {
			return r, nil
		}
	}
	r.Outcome = "unknown"
	if ctx.Err() != nil {
		return r, ErrDevice
	}
	if reply, err := p.query(command, value); err != nil || reply != "OK" {
		return r, ErrDevice
	}
	// Read back the relevant field immediately; transitions are reported as such.
	actual, err := p.query(command, "?")
	if err != nil {
		return r, err
	}
	switch command {
	case "POWR":
		r.Power = powerLabel(actual)
		r.Input = ""
		r.Mute = ""
		if value == "1" && (actual != "1" && actual != "3") || value == "0" && (actual != "0" && actual != "2") {
			return r, ErrDevice
		}
	case "INPT":
		if actual != value {
			return r, ErrDevice
		}
		r.Input = actual
	case "AVMT":
		if actual != value {
			return r, ErrDevice
		}
		r.Mute = actual
	}
	r.ObservedAt = time.Now().UTC()
	r.Outcome = "applied"
	return r, nil
}
