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
const nasROInventory = "e754b8042d06f3d73f9a50a87f5e8799a6d1e4113c8a1ee9de0f53771cc3e6de"
const nasROPassword = "/run/secrets/nas-ro/password"

const guideDigest = "293533df5e302762e8ebb7e4c54782124402fcb3e407142205ae829a0239e5c0"

// Only reviewed topics and root positions reach the reader. No child directory names.
type nasGuide struct {
	GlobalRules string
	NASRules    string
	Hints       map[string][]int
}

func parseGuide(raw, digest string) (nasGuide, error) {
	var guide nasGuide
	if len(raw) > 32000 || fmt.Sprintf("%x", sha256.Sum256([]byte(raw))) != digest || json.Unmarshal([]byte(raw), &guide) != nil || !validPolicy(guide.GlobalRules) || !validPolicy(guide.NASRules) || len(guide.Hints) == 0 {
		return nasGuide{}, ErrUnavailable
	}
	for topic, ids := range guide.Hints {
		if strings.TrimSpace(topic) == "" || len(ids) == 0 {
			return nasGuide{}, ErrUnavailable
		}
		for i, id := range ids {
			if id < 0 || id >= 12 || slices.Contains(ids[:i], id) {
				return nasGuide{}, ErrUnavailable
			}
		}
	}
	return guide, nil
}

type nasRO struct {
	guide    nasGuide
	roots    []string
	password func() (string, error)
}

func loadNASRO() (*nasRO, error) {
	if _, exists := os.LookupEnv("NAS_SERVICE_RO_USERS"); exists {
		return nil, ErrUnavailable
	}
	flag, roots := os.Getenv("NAS_SERVICE_RO_ENABLED"), os.Getenv("NAS_SERVICE_RO_ROOTS")
	if flag == "" || flag == "false" {
		if roots != "" || os.Getenv("NAS_SERVICE_RO_GUIDE") != "" {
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
	if ro.guide, err = parseGuide(os.Getenv("NAS_SERVICE_RO_GUIDE"), guideDigest); err != nil {
		return nil, err
	}
	if _, err = ro.password(); err != nil {
		return nil, err
	}
	return ro, nil
}

func parseNASRO(roots, digest string) (*nasRO, error) {
	ro := &nasRO{password: readNASROPassword}
	if json.Unmarshal([]byte(roots), &ro.roots) != nil || len(ro.roots) != 12 {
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
	return readNASPassword(nasROPassword)
}

func readNASPassword(filename string) (string, error) {
	raw, err := os.ReadFile(filename)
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
