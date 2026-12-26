package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

// Pin the reviewed share inventory without publishing folder names.
const nasROInventory = "37a3a68de252016ef79416988389b78926033c80c96d3a6c50eee9b04f1e609c"
const nasROPassword = "/run/secrets/nas-ro/password"

type nasRO struct {
	roots    []string
	password func() (string, error)
}

func loadNASRO() (*nasRO, error) {
	if _, exists := os.LookupEnv("NAS_SERVICE_RO_USERS"); exists {
		return nil, ErrUnavailable
	}
	flag, roots := os.Getenv("NAS_SERVICE_RO_ENABLED"), os.Getenv("NAS_SERVICE_RO_ROOTS")
	if flag == "" || flag == "false" {
		if roots != "" {
			return nil, ErrUnavailable
		}
		return nil, nil
	}
	if flag != "true" || os.Getenv("NAS_FILES_ENABLED") != "true" || os.Getenv("NAS_FILES_ROOT") != "" {
		return nil, ErrUnavailable
	}
	ro, err := parseNASRO(roots, nasROInventory)
	if err != nil {
		return nil, err
	}
	if _, err = ro.password(); err != nil {
		return nil, err
	}
	return ro, nil
}

func parseNASRO(roots, digest string) (*nasRO, error) {
	ro := &nasRO{password: readNASROPassword}
	if json.Unmarshal([]byte(roots), &ro.roots) != nil || len(ro.roots) != 15 {
		return nil, ErrUnavailable
	}
	slices.Sort(ro.roots)
	for i, r := range ro.roots {
		if (i > 0 && ro.roots[i-1] == r) || !nasROPath(r) || strings.Count(r, "/") != 1 {
			return nil, ErrUnavailable
		}
	}
	if fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(ro.roots, "\n")))) != digest {
		return nil, ErrUnavailable
	}
	return ro, nil
}

func readNASROPassword() (string, error) {
	raw, err := os.ReadFile(nasROPassword)
	defer clear(raw)
	if err != nil || len(raw) < 20 || len(raw) > 1024 || !utf8.Valid(raw) || strings.ContainsAny(string(raw), "\r\n\x00") {
		return "", ErrUnavailable
	}
	return string(raw), nil
}

func (n *nasWorkspace) admits(v accessSession) bool {
	return n != nil && v.user != "" && (v.role == "admin" || n.ro != nil && v.role == "user")
}

func nasROPath(p string) bool {
	if !nasPath(p) {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(p[1:]), "/") {
		if part == "" || strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") || strings.ContainsAny(part[:1], "#@.$") {
			return false
		}
		switch part {
		case "home", "homes", "docker", "system", "系統":
			return false
		}
		for _, fragment := range []string{"備份", "backup", "back-up", "back_up", "snapshot"} {
			if strings.Contains(part, fragment) {
				return false
			}
		}
	}
	return true
}
