package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"connie/internal/local/agentadapter"
	"connie/internal/pkg/privatefs"
	"github.com/pelletier/go-toml/v2"
)

// Only references and opt-ins may cross the control socket. Paths, executable
// commands and configuration values are always resolved locally.
type Selection struct {
	Mode  string   `json:"mode"`
	Names []string `json:"names,omitempty"`
}

func (s Selection) Allows(name string) bool {
	return s.Mode == "all" || s.Mode == "selected" && slices.Contains(s.Names, name)
}

type Profile struct {
	Auth        bool      `json:"auth"`
	Preferences bool      `json:"preferences"`
	Skills      Selection `json:"skills"`
	MCP         Selection `json:"mcp"`
}

type CodexPolicy struct {
	Router  Profile   `json:"router"`
	Worker  Profile   `json:"worker"`
	History Selection `json:"history"`
}

func validName(s string) bool {
	return len(s) > 0 && len(s) <= 128 && utf8.ValidString(s) && !strings.HasPrefix(s, ".") &&
		!strings.ContainsAny(s, "/\\") && strings.IndexFunc(s, unicode.IsControl) < 0
}

func parsePolicy(raw []byte) (CodexPolicy, error) {
	var p CodexPolicy
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF {
		return p, ErrBinding
	}
	for _, s := range []Selection{p.Router.Skills, p.Router.MCP, p.Worker.Skills, p.Worker.MCP, p.History} {
		if s.Mode != "off" && s.Mode != "selected" && s.Mode != "all" || len(s.Names) > 128 {
			return p, ErrBinding
		}
		for _, name := range s.Names {
			if !validName(name) {
				return p, ErrBinding
			}
		}
	}
	return p, nil
}

func LoadPolicy(base string) (CodexPolicy, error) {
	var raw json.RawMessage
	err := privatefs.ReadJSON(filepath.Join(base, "config", "codex.json"), &raw)
	if errors.Is(err, os.ErrNotExist) {
		profile := Profile{Skills: Selection{Mode: "off"}, MCP: Selection{Mode: "off"}}
		return CodexPolicy{Router: profile, Worker: profile, History: Selection{Mode: "all"}}, nil
	}
	if err != nil {
		return CodexPolicy{}, err
	}
	return parsePolicy(raw)
}

func (p CodexPolicy) role(name string) Profile {
	if name == "worker" {
		return p.Worker
	}
	return p.Router
}

func personalHome() string {
	user, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if path := os.Getenv("CODEX_HOME"); path != "" && !filepath.IsAbs(path) {
		return ""
	}
	path := agentadapter.CodexHome(user, os.Getenv("CODEX_HOME"))
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(canonical) {
		return ""
	}
	return canonical
}

func personalAuth(source string) string {
	if source == "" {
		return ""
	}
	path := filepath.Join(source, "auth.json")
	f, err := privatefs.Open(path, os.O_RDONLY, false)
	if err != nil {
		return ""
	}
	f.Close()
	return path
}

func readSource(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrBinding
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return nil, ErrBinding
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return nil, ErrBinding
	}
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, ErrBinding
	}
	return data, nil
}

func readSettings(path string) (map[string]any, error) {
	data, err := readSource(path)
	settings := map[string]any{}
	if err != nil || len(data) == 0 {
		return settings, err
	}
	if filepath.Ext(path) == ".json" {
		err = json.Unmarshal(data, &settings)
	} else {
		err = toml.Unmarshal(data, &settings)
	}
	if err != nil || settings == nil {
		return nil, ErrBinding
	}
	return settings, nil
}

func userSettings(source string) (map[string]any, error) {
	if source == "" {
		return nil, ErrBinding
	}
	cfg, err := readSettings(filepath.Join(source, "config.json"))
	if err != nil {
		return nil, err
	}
	main, err := readSettings(filepath.Join(source, "config.toml"))
	if err != nil {
		return nil, err
	}
	for key, value := range main {
		cfg[key] = value
	}
	return cfg, nil
}

type profileInputs struct {
	config       []byte
	instructions string
	servers      map[string]any
	skills       map[string]string
	auth         string
}

func (r *Runtime) profileInputs(p Profile, source string) (profileInputs, error) {
	var in profileInputs
	if p.Auth {
		in.auth = personalAuth(source)
		if in.auth == "" {
			return in, ErrUnavailable
		}
	}
	if p.Skills.Mode != "off" {
		in.skills = personalSkills(source)
		for name := range in.skills {
			if !p.Skills.Allows(name) {
				delete(in.skills, name)
			}
		}
	}
	if !p.Preferences && p.MCP.Mode == "off" {
		return in, nil
	}
	cfg, err := userSettings(source)
	if err != nil {
		return in, err
	}
	out := map[string]any{}
	if p.Preferences {
		// Do not copy trust, providers, shell environment, hooks or sandbox rules.
		for _, name := range []string{"model", "model_reasoning_effort", "model_reasoning_summary", "model_verbosity", "personality", "service_tier"} {
			if v, ok := cfg[name].(string); ok {
				out[name] = v
			}
		}
		instructions, err := readSource(filepath.Join(source, "instructions.md"))
		if err != nil || len(instructions) > 32768 || !utf8.Valid(instructions) {
			return in, ErrBinding
		}
		in.instructions = string(instructions)
		if text, ok := cfg["developer_instructions"].(string); ok && text != "" {
			in.instructions += "\n" + text
		}
		if file, ok := cfg["model_instructions_file"].(string); ok && file != "" {
			if filepath.IsAbs(file) {
				file, err = filepath.Rel(source, file)
			}
			if err != nil || !filepath.IsLocal(file) {
				return in, ErrBinding
			}
			path := filepath.Join(source, file)
			real, err := filepath.EvalSymlinks(path)
			if err != nil || real != path || filepath.Ext(path) != ".md" {
				return in, ErrBinding
			}
			data, err := readSource(path)
			if err != nil || !utf8.Valid(data) {
				return in, ErrBinding
			}
			in.instructions += "\n" + string(data)
		}
		if len(in.instructions) > 65536 {
			return in, ErrBinding
		}
	}
	if p.MCP.Mode != "off" {
		overlay, err := readSettings(filepath.Join(filepath.Dir(r.home), "config", r.role+"-mcp.toml"))
		if err != nil {
			return in, err
		}
		in.servers = mergeServers(cfg, overlay, p.MCP)
		if len(in.servers) > 0 {
			out["mcp_servers"] = in.servers
		}
	}
	if len(out) > 0 {
		in.config, err = toml.Marshal(out)
	}
	return in, err
}

func mergeServers(local, overlay map[string]any, selection Selection) map[string]any {
	selected := make(map[string]any)
	for _, settings := range []map[string]any{local, overlay} {
		servers, _ := settings["mcp_servers"].(map[string]any)
		for name, item := range servers {
			server, ok := item.(map[string]any)
			if !validName(name) || !serverName.MatchString(name) || !selection.Allows(name) || !ok {
				continue
			}
			if enabled, ok := server["enabled"].(bool); ok && !enabled {
				delete(selected, name)
				continue
			}
			selected[name] = server
		}
	}
	return selected
}

func personalSkills(source string) map[string]string {
	result := map[string]string{}
	if source != "" {
		addSkills(result, filepath.Join(source, "skills"))
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		addSkills(result, filepath.Join(home, ".agents", "skills"))
	}
	return result
}

func addSkills(result map[string]string, dir string) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		name := entry.Name()
		if !validName(name) || strings.EqualFold(name, "collab") || result[name] != "" {
			continue
		}
		target, err := filepath.EvalSymlinks(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		info, err := os.Lstat(filepath.Join(target, "SKILL.md"))
		if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			result[name] = target
		}
	}
}

type managedProfile struct {
	Auth       string            `json:"auth,omitempty"`
	Links      map[string]string `json:"links,omitempty"`
	ConfigHash string            `json:"config_hash,omitempty"`
	Pending    *managedProfile   `json:"pending,omitempty"`
}

func (m managedProfile) ownsConfig(data []byte) bool {
	hash := profileHash(data)
	return hash != "" && (hash == m.ConfigHash || m.Pending != nil && hash == m.Pending.ConfigHash)
}

// A sync can stop after any individual write. Recover only targets actually
// installed, keeping previous targets for changes that never took effect.
func (m *managedProfile) recoverLinks(home string) error {
	if m.Pending == nil {
		return nil
	}
	if link, err := os.Readlink(filepath.Join(home, "auth.json")); err == nil && link == m.Pending.Auth {
		m.Auth = link
	}
	dir := filepath.Join(home, "skills")
	for name, target := range m.Pending.Links {
		if !validName(name) || strings.EqualFold(name, "collab") {
			return ErrBinding
		}
		if link, err := os.Readlink(filepath.Join(dir, name)); err == nil && link == target {
			if m.Links == nil {
				m.Links = map[string]string{}
			}
			m.Links[name] = target
		}
	}
	return nil
}

func canManageLink(path, previous string) bool {
	current, err := os.Readlink(path)
	return os.IsNotExist(err) || err == nil && current == previous
}

// Record intent before creating any links. Never claim an existing user
// symlink, even when its destination matches the requested skill.
func (m managedProfile) stage(path string, next managedProfile) error {
	m.Pending = &next
	raw, err := json.Marshal(m)
	if err != nil || len(raw) > 1<<20 {
		return ErrBinding
	}
	return privatefs.Write(path, raw)
}

func profileHash(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Remove only links that still point at the exact target recorded by Connie.
// A replacement by a local or workspace skill always wins.
func syncLink(path, previous, target string, skill bool) (string, error) {
	existing, err := os.Readlink(path)
	if err == nil && existing == previous && previous != "" {
		if previous == target {
			return target, nil
		}
		if err := os.Remove(path); err != nil {
			return "", err
		}
	} else if !os.IsNotExist(err) {
		if skill || target == "" {
			return "", nil
		}
		return "", ErrBinding
	}
	if target == "" {
		return "", nil
	}
	if err := os.Symlink(target, path); err != nil {
		return "", err
	}
	return target, nil
}

func (r *Runtime) prepareProfile() (profileInputs, error) {
	var in profileInputs
	if !safeLocation(r.home) {
		return in, ErrBinding
	}
	p, err := LoadPolicy(filepath.Dir(r.home))
	if err != nil {
		return in, err
	}
	role := p.role(r.role)
	var old managedProfile
	manifest := filepath.Join(r.home, ".connie-profile.json")
	err = privatefs.ReadJSON(manifest, &old)
	if err != nil && !os.IsNotExist(err) {
		return in, err
	}
	if os.IsNotExist(err) && !role.Auth && !role.Preferences && role.Skills.Mode == "off" && role.MCP.Mode == "off" {
		return in, nil
	}
	source := personalHome()
	if source != "" && (source == r.home || strings.HasPrefix(source, r.home+"/") || strings.HasPrefix(r.home, source+"/")) {
		return in, ErrBinding
	}
	in, err = r.profileInputs(role, source)
	if err != nil {
		return in, err
	}
	dir := filepath.Join(r.home, "skills")
	if len(old.Links)+len(in.skills) > 0 || old.Pending != nil && len(old.Pending.Links) > 0 {
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return in, err
		}
		if privatefs.CheckDirectory(dir) != nil {
			return in, ErrBinding
		}
	}
	if err := old.recoverLinks(r.home); err != nil {
		return in, err
	}
	auth := filepath.Join(r.home, "auth.json")
	if in.auth != "" && !canManageLink(auth, old.Auth) {
		return in, ErrBinding
	}
	tracked := managedProfile{Auth: in.auth, Links: map[string]string{}, ConfigHash: profileHash(in.config)}
	for name, target := range in.skills {
		if canManageLink(filepath.Join(dir, name), old.Links[name]) {
			tracked.Links[name] = target
		}
	}
	path := filepath.Join(r.home, "config.toml")
	var current []byte
	if old.ConfigHash != "" || old.Pending != nil && old.Pending.ConfigHash != "" || len(in.config) > 0 {
		current, err = readSource(path)
		if err != nil || current != nil && !old.ownsConfig(current) {
			return in, ErrBinding
		}
		if current != nil {
			old.ConfigHash = profileHash(current)
		}
	}
	interrupted := old.Pending != nil
	old.Pending = nil
	before, _ := json.Marshal(old)
	after, _ := json.Marshal(tracked)
	changed := !bytes.Equal(before, after)
	if changed {
		if err := old.stage(manifest, tracked); err != nil {
			return in, err
		}
	}
	if current != nil || len(in.config) > 0 {
		if len(in.config) == 0 && current != nil {
			err = os.Remove(path)
		} else if !bytes.Equal(current, in.config) {
			err = privatefs.Write(path, in.config)
		}
		if err != nil {
			return in, err
		}
	}
	if len(old.Links)+len(tracked.Links) > 0 {
		for name := range old.Links {
			if !validName(name) || strings.EqualFold(name, "collab") {
				return in, ErrBinding
			}
			if _, ok := tracked.Links[name]; !ok {
				if _, err := syncLink(filepath.Join(dir, name), old.Links[name], "", true); err != nil {
					return in, err
				}
			}
		}
		for name, target := range tracked.Links {
			link, err := syncLink(filepath.Join(dir, name), old.Links[name], target, true)
			if err != nil {
				return in, err
			}
			if link == "" {
				delete(tracked.Links, name)
				changed = true
			}
		}
	}
	tracked.Auth, err = syncLink(auth, old.Auth, in.auth, false)
	if err != nil {
		return in, err
	}
	if changed || interrupted {
		err = privatefs.WriteJSON(manifest, tracked)
	}
	return in, err
}
