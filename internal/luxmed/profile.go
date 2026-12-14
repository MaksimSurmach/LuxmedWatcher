package luxmed

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	stateFile  = "storage-state.json"
	portalHost = "portalpacjenta.luxmed.pl"
)

// Keep the Playwright storageState format shared with profile-store.mjs.
// Origins can include unrelated local storage that only the viewer understands.
type storedProfile struct {
	Account string `json:"accountId"`
	State   struct {
		Cookies []profileCookie   `json:"cookies"`
		Origins []json.RawMessage `json:"origins"`
	} `json:"storageState"`
}

type profileCookie struct {
	Name         string  `json:"name"`
	Value        string  `json:"value"`
	Domain       string  `json:"domain"`
	Path         string  `json:"path"`
	Expires      float64 `json:"expires"`
	HTTPOnly     bool    `json:"httpOnly"`
	Secure       bool    `json:"secure"`
	SameSite     string  `json:"sameSite"`
	PartitionKey string  `json:"partitionKey,omitempty"`
}

func openProfile(dir, id string) (*os.Root, error) {
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, ErrResponse
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		return nil, ErrResponse
	}
	account, err := root.Lstat(id)
	if err != nil {
		return nil, err
	}
	if !account.IsDir() || account.Mode().Perm()&0077 != 0 {
		return nil, ErrResponse
	}
	sub, err := root.OpenRoot(id)
	if err != nil {
		return nil, err
	}
	if opened, err := sub.Stat("."); err != nil || !os.SameFile(account, opened) || opened.Mode().Perm()&0077 != 0 {
		sub.Close()
		return nil, ErrResponse
	}
	return sub, nil
}

func (p *storedProfile) load(root *os.Root, id string) error {
	info, err := root.Lstat(stateFile)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return ErrResponse
	}
	f, err := root.Open(stateFile)
	if err != nil {
		return err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return ErrResponse
	}
	data, err := io.ReadAll(io.LimitReader(f, maxResponseSize+1))
	if err != nil || len(data) > maxResponseSize || json.Unmarshal(data, p) != nil || p.Account != id || p.State.Cookies == nil || p.State.Origins == nil {
		return ErrResponse
	}
	return nil
}

func (p *storedProfile) save(root *os.Root) error {
	b, err := json.Marshal(p)
	if err != nil || len(b) > maxResponseSize {
		return ErrResponse
	}
	tmp := stateFile + "." + rand.Text()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, stateFile)
}

// Requests never leave this origin. Playwright prefixes domain cookies
// with a dot and uses -1 to represent session cookies.
func (c profileCookie) applies(resource string) bool {
	return (c.Domain == portalHost || c.Domain == "."+portalHost || c.Domain == ".luxmed.pl") &&
		c.PartitionKey == "" && c.Path != "" && (c.Expires == -1 || c.Expires > float64(time.Now().Unix())) &&
		(resource == c.Path || strings.HasPrefix(resource, strings.TrimSuffix(c.Path, "/")+"/"))
}

func (p *storedProfile) token(name, resource string) string {
	for _, c := range p.State.Cookies {
		if strings.EqualFold(c.Name, name) && c.applies(resource) {
			return c.Value
		}
	}
	return ""
}

// JWT expiry is a refresh hint. Only the portal authenticates the session.
func (p *storedProfile) expiry(resource string) int64 {
	resource, _, _ = strings.Cut(resource, "?")
	token := p.token("authorization-token", resource)
	if len(token) > 16384 {
		return 0
	}
	_, rest, _ := strings.Cut(token, ".")
	payload, _, _ := strings.Cut(rest, ".")
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(payload, "="))
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err != nil || json.Unmarshal(data, &claims) != nil || claims.Exp > 253402300799 {
		return 0
	}
	return claims.Exp
}

func (p *storedProfile) applyCookies(resource string, updates []*http.Cookie) {
	for _, c := range updates {
		if c.Partitioned || c.Valid() != nil {
			continue
		}
		next := profileCookie{
			Name: c.Name, Value: c.Value, Domain: portalHost, Path: c.Path,
			HTTPOnly: c.HttpOnly, Secure: c.Secure, Expires: -1, SameSite: "Lax",
		}
		if c.Domain != "" {
			next.Domain = "." + strings.TrimPrefix(strings.ToLower(c.Domain), ".")
			if next.Domain != "."+portalHost && next.Domain != ".luxmed.pl" {
				continue
			}
		}
		if !strings.HasPrefix(c.Path, "/") {
			next.Path = path.Dir(resource)
		}
		switch c.SameSite {
		case http.SameSiteNoneMode:
			next.SameSite = "None"
		case http.SameSiteStrictMode:
			next.SameSite = "Strict"
		}
		if c.MaxAge > 0 {
			next.Expires = float64(time.Now().Unix() + int64(c.MaxAge))
		} else if !c.Expires.IsZero() {
			next.Expires = float64(c.Expires.Unix())
		}
		kept := p.State.Cookies[:0]
		for _, old := range p.State.Cookies {
			if old.Name != next.Name || old.Path != next.Path || strings.TrimPrefix(old.Domain, ".") != strings.TrimPrefix(next.Domain, ".") || old.PartitionKey != "" {
				kept = append(kept, old)
			}
		}
		if c.MaxAge >= 0 && next.applies(next.Path) {
			kept = append(kept, next)
		}
		p.State.Cookies = kept
	}
}
