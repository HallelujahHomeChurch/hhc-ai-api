package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/HallelujahHomeChurch/hhc-ai-api/internal/projector"
)

type config struct {
	Listen, Certificate, Key string
	Devices                  map[string]projector.Device
	WebUI, LINE              projector.Credentials
}

func load(path string) (config, error) {
	var c config
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 16384))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil {
		return c, projector.ErrArgs
	}
	if dec.Decode(new(any)) != io.EOF {
		return c, projector.ErrArgs
	}
	address, err := netip.ParseAddrPort(c.Listen)
	if err != nil || !netip.MustParsePrefix("100.64.0.0/10").Contains(address.Addr()) || address.Port() < 1024 || c.Certificate == "" || c.Key == "" {
		return c, projector.ErrArgs
	}
	return c, nil
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("projector configuration missing")
	}
	c, err := load(os.Args[1])
	if err != nil {
		log.Fatal("projector configuration invalid")
	}
	controller, err := projector.New(c.Devices)
	if err != nil {
		log.Fatal("projector device configuration invalid")
	}
	handler, err := projector.Handler(controller, []projector.Credentials{c.WebUI, c.LINE})
	if err != nil {
		log.Fatal("projector caller configuration invalid")
	}
	server := &http.Server{Addr: c.Listen, Handler: handler, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13}, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	if err = server.ListenAndServeTLS(c.Certificate, c.Key); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal("projector server unavailable")
	}
}
