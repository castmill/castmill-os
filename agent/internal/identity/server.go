package identity

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// The socket protocol: one JSON object per line each way, one request at a
// time per connection.
//
//	{"id": "7", "method": "keys", "args": {"port": "HDMI-A-1"}}
//	{"id": "7", "ok": true, "data": {...}}  or  {"id": "7", "ok": false, "error": "..."}
const (
	maxLine     = 64 << 10
	idleTimeout = 10 * time.Second
)

// Request is one call to the service.
type Request struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Args   json.RawMessage `json:"args,omitempty"`
}

// Reply answers a Request.
type Reply struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

// Server answers requests on a Unix socket for the users in Allow.
type Server struct {
	Svc   *Service
	Log   *slog.Logger
	Allow []int // peer uids served: root and the agent
	// peer returns the uid of the process at the other end (SO_PEERCRED).
	peer func(*net.UnixConn) (int, error)
}

// Listen creates the socket at path, mode 0660, group gid (-1: unchanged).
func Listen(path string, gid int) (*net.UnixListener, error) {
	if st, err := os.Lstat(path); err == nil {
		if st.Mode().Type() != fs.ModeSocket {
			return nil, fmt.Errorf("%s exists and isn't a socket", path)
		}
		_ = os.Remove(path)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	if gid >= 0 {
		if err := os.Chown(path, -1, gid); err != nil {
			ln.Close()
			return nil, err
		}
	}
	return ln, nil
}

// Serve answers connections until ctx ends.
func (srv *Server) Serve(ctx context.Context, ln *net.UnixListener) error {
	go func() { <-ctx.Done(); ln.Close() }()
	peer := srv.peer
	if peer == nil {
		peer = peerUID
	}
	for {
		c, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		uid, err := peer(c)
		if err != nil || !slices.Contains(srv.Allow, uid) {
			srv.Log.Warn("connection refused", "uid", uid, "err", err)
			c.Close()
			continue
		}
		go srv.conn(c)
	}
}

func (srv *Server) conn(c net.Conn) {
	defer c.Close()
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 4096), maxLine)
	enc := json.NewEncoder(c)
	for {
		_ = c.SetDeadline(time.Now().Add(idleTimeout))
		if !sc.Scan() {
			if errors.Is(sc.Err(), bufio.ErrTooLong) {
				_ = enc.Encode(Reply{Error: "request too long"})
			}
			return
		}
		var req Request
		var rep Reply
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			rep = Reply{Error: "invalid request: " + err.Error()}
		} else {
			data, err := srv.Svc.Handle(req.Method, req.Args)
			rep = Reply{ID: req.ID, OK: err == nil, Data: data}
			if err != nil {
				rep.Error = err.Error()
			}
		}
		if err := enc.Encode(rep); err != nil {
			return
		}
	}
}

// Info is the answer to "info".
type Info struct {
	PCID         string   `json:"pc_id,omitempty"`
	Source       string   `json:"id_source,omitempty"`
	SourceError  string   `json:"id_source_error,omitempty"`
	HWPending    bool     `json:"hw_pending,omitempty"` // the hardware store is empty, or holds another board's EFI record, and waits for persist
	PCIDMismatch bool     `json:"pc_id_mismatch,omitempty"`
	PCIDLookup   bool     `json:"pc_id_lookup,omitempty"` // pc_id is HMAC(K) until Castmill's host lookup settles it
	Dev          bool     `json:"dev,omitempty"`
	PairAsNew    bool     `json:"pair_as_new,omitempty"`
	Outputs      []Output `json:"outputs"`
}

// KeyInfo is one public key.
type KeyInfo struct {
	Scope      string `json:"scope"`
	KID        string `json:"kid"`
	Alg        int    `json:"alg"`
	SPKI       string `json:"spki"` // base64url
	Storage    string `json:"storage"`
	Derivation string `json:"derivation"`
	MinRelease string `json:"min_release"`
}

// Keys is the answer to "keys".
type Keys struct {
	PortKey   string    `json:"port_key"`
	Connector string    `json:"connector"`
	Keys      []KeyInfo `json:"keys"`
}

// Signature is one signature of "sign".
type Signature struct {
	KID  string     `json:"kid"`
	Alg  int        `json:"alg"`
	SPKI string     `json:"spki"`
	Sig  string     `json:"sig"`
	Host *Signature `json:"host,omitempty"`
}

// SignArgs are the arguments of "sign".
type SignArgs struct {
	Purpose string `json:"purpose"`
	Subject string `json:"subject"`
	Nonce   string `json:"nonce"`
	Port    string `json:"port"`
	KID     string `json:"kid,omitempty"`
	// HostKID picks the host key that signs a register: one of the host's
	// derivations (only v1 in this release; empty means v1).
	HostKID string `json:"host_kid,omitempty"`
}

// PersistResult is the answer to "persist".
type PersistResult struct {
	Written []string `json:"written"`
	Reason  string   `json:"reason,omitempty"`
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Handle answers one request.
func (s *Service) Handle(method string, args json.RawMessage) (any, error) {
	decode := func(v any) error {
		if len(args) == 0 {
			return nil
		}
		dec := json.NewDecoder(bytes.NewReader(args))
		dec.DisallowUnknownFields()
		if err := dec.Decode(v); err != nil {
			return fmt.Errorf("invalid arguments: %w", err)
		}
		return nil
	}
	switch method {
	case "info":
		return s.Info(), nil
	case "keys":
		var a struct {
			Port string `json:"port"`
		}
		if err := decode(&a); err != nil {
			return nil, err
		}
		return s.Keys(a.Port)
	case "sign":
		var a SignArgs
		if err := decode(&a); err != nil {
			return nil, err
		}
		return s.Sign(a)
	case "persist":
		var g Gates
		if err := decode(&g); err != nil {
			return nil, err
		}
		w, reason, err := s.Persist(g)
		if err != nil {
			return nil, err
		}
		return PersistResult{Written: append([]string{}, w...), Reason: reason}, nil
	case "rotate", "enroll", "adopt":
		return nil, errors.New("not supported by this release")
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

// Info describes the identity and the outputs.
func (s *Service) Info() Info {
	s.mu.Lock()
	in := Info{Source: s.source, SourceError: s.sourceErr, HWPending: s.hwPending, PCIDLookup: s.lookup, Dev: s.Cfg.Dev}
	if s.rec != nil {
		in.PCID = s.rec.PCID
	}
	s.mu.Unlock()
	if legacy := s.legacyID(); legacy != "" && in.PCID != "" && legacy != in.PCID {
		in.PCIDMismatch = true
	}
	if _, err := os.Lstat(filepath.Join(s.Cfg.DataDir, PairAsNewFile)); err == nil {
		in.PairAsNew = true
	}
	in.Outputs = Ports(s.Cfg.SysRoot)
	if in.Outputs == nil {
		in.Outputs = []Output{}
	}
	return in
}

// PairAsNewFile in the identity directory: castmill.conf asked for this
// device to pair as a new one (written by "castmill-agent provision").
const PairAsNewFile = "pair-as-new"

type derived struct {
	label Label
	key   ed25519.PrivateKey
	spki  []byte
	kid   string
}

// derive returns the output's port and its keys and the host's, output
// first. An empty port returns only the host's keys.
func (s *Service) derive(port string) (Output, []derived, error) {
	rec, err := s.root()
	if err != nil {
		return Output{}, nil, err
	}
	var o Output
	labels := hostLabels()
	if port != "" {
		var ok bool
		o, ok = FindPort(Ports(s.Cfg.SysRoot), port)
		if !ok {
			return Output{}, nil, fmt.Errorf("no output %q", port)
		}
		labels, err = Labels(o.PortKey)
		if err != nil {
			return Output{}, nil, err
		}
	}
	var out []derived
	for _, l := range labels {
		k, err := DeriveKey(rec.K, l.String)
		if err != nil {
			return Output{}, nil, err
		}
		spki := SPKI(k.Public().(ed25519.PublicKey))
		out = append(out, derived{label: l, key: k, spki: spki, kid: KID(spki)})
	}
	return o, out, nil
}

// Keys returns the public keys of an output (by connector name or port
// key) and of the host. An empty port returns only the host's keys.
func (s *Service) Keys(port string) (Keys, error) {
	o, ds, err := s.derive(port)
	if err != nil {
		return Keys{}, err
	}
	res := Keys{PortKey: o.PortKey, Connector: o.Connector}
	for _, d := range ds {
		res.Keys = append(res.Keys, KeyInfo{Scope: d.label.Scope, KID: d.kid, Alg: d.label.Alg, SPKI: b64(d.spki),
			Storage: "os_root", Derivation: d.label.Derivation, MinRelease: d.label.MinRelease})
	}
	return res, nil
}

// Sign signs a register, login or upgrade challenge with an output's key.
// The service builds the message itself; a register also gets the host's
// signature over the output's kid. Rotation and enrollment are not in this
// release, and "host" is never signed alone.
func (s *Service) Sign(a SignArgs) (Signature, error) {
	if a.Port == "" {
		return Signature{}, errors.New("sign requires an output port")
	}
	switch a.Purpose {
	case "register", "login", "upgrade":
	default:
		return Signature{}, fmt.Errorf("purpose %q is not signed", a.Purpose)
	}
	if !ValidNonce(a.Nonce) {
		return Signature{}, errNonce
	}
	_, castmillURL := s.settings()
	origin, err := Origin(castmillURL)
	if err != nil {
		return Signature{}, fmt.Errorf("no Castmill origin: %w", err)
	}
	o, ds, err := s.derive(a.Port)
	if err != nil {
		return Signature{}, err
	}
	rec, err := s.root()
	if err != nil {
		return Signature{}, err
	}
	hwIDs := []string{rec.PCID + "-" + o.Connector, rec.PCID + "-" + o.PortKey}
	// The hardware_id the agent uses in this release: its machine ID may
	// differ from pc_id (a moved disk, a replaced disk copy, the tripwire).
	if legacy := s.legacyID(); legacy != "" {
		hwIDs = append(hwIDs, legacy+"-"+o.Connector)
	}
	ok := false
	switch a.Purpose {
	case "register":
		ok = slices.Contains(hwIDs, a.Subject)
	case "login":
		ok = slices.Contains(hwIDs, a.Subject) || uuidRE.MatchString(a.Subject)
	case "upgrade":
		ok = uuidRE.MatchString(a.Subject)
	}
	if !ok {
		return Signature{}, fmt.Errorf("subject %q isn't this output's", a.Subject)
	}
	// pick finds a key of scope by kid, among every derivation; an empty
	// kid is the first (v1, the only one in this release).
	pick := func(scope, kid string) (derived, bool) {
		for _, d := range ds {
			if d.label.Scope == scope && (kid == "" || d.kid == kid) {
				return d, true
			}
		}
		return derived{}, false
	}
	out, ok := pick("output", a.KID)
	if !ok {
		return Signature{}, fmt.Errorf("kid %q isn't a key of this output", a.KID)
	}
	sign := func(d derived, purpose, extra string) (Signature, error) {
		msg, err := Build(Fields{Purpose: purpose, Origin: origin, Subject: a.Subject, KID: d.kid,
			Alg: d.label.Alg, Nonce: a.Nonce, Extra: extra})
		if err != nil {
			return Signature{}, err
		}
		return Signature{KID: d.kid, Alg: d.label.Alg, SPKI: b64(d.spki), Sig: b64(ed25519.Sign(d.key, msg))}, nil
	}
	sig, err := sign(out, a.Purpose, "")
	if err != nil {
		return Signature{}, err
	}
	if a.Purpose == "register" {
		host, ok := pick("host", a.HostKID)
		if !ok {
			return Signature{}, fmt.Errorf("host_kid %q isn't a key of this host", a.HostKID)
		}
		h, err := sign(host, "host", out.kid)
		if err != nil {
			return Signature{}, err
		}
		sig.Host = &h
	}
	return sig, nil
}
