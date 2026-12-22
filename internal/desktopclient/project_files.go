package desktopclient

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/lima-vm/sshocker/pkg/reversesshfs"

	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

// ProjectFiles is valid only for the lifetime of the pinned export. Downloads
// uses the environment root, never a guest-replaceable Downloads directory.
type ProjectFiles struct {
	Host, Guest string
	Entries     *reversesshfs.ProjectEntries
	Readonly    bool
}

type ProjectFile struct {
	Path     string `json:"path"`
	Version  string `json:"version"`
	Readonly bool   `json:"readonly,omitempty"`
	relative string
}

func (p ProjectFiles) Active() bool {
	return p.Entries != nil && filepath.IsAbs(p.Host) && path.IsAbs(p.Guest) && p.Guest != "/" &&
		!strings.HasPrefix(p.Host, `\\`) && p.Entries.Matches(p.Host)
}

// Resolve only guest names, and only relative to the authorized export.
// In particular, an identical spelling on the two machines is not a grant.
func (p ProjectFiles) Lookup(guest string) ProjectFile {
	if p.Entries == nil || !utf8.ValidString(guest) || strings.ContainsAny(guest, "\x00\\") || path.Clean(guest) != guest {
		return ProjectFile{}
	}
	rel := "."
	if guest != p.Guest {
		tail, ok := strings.CutPrefix(guest, p.Guest+"/")
		if !ok || !filepath.IsLocal(filepath.FromSlash(tail)) {
			return ProjectFile{}
		}
		rel = tail
	}
	version := p.Entries.Version(rel)
	if version == "" {
		return ProjectFile{}
	}
	return ProjectFile{Path: filepath.Join(p.Host, filepath.FromSlash(rel)), Version: version, Readonly: p.Readonly, relative: rel}
}

func (p ProjectFiles) Rename(file ProjectFile, name string) error {
	if p.Readonly || !p.Active() || file.Version == "" {
		return os.ErrPermission
	}
	return p.Entries.Rename(file.relative, name, file.Version)
}

// SSHFS does not support RENAME_NOREPLACE. The export owner chooses
// both the temporary basename and the final basename *before* the copy.
// A reply can only acknowledge completion of that one temporary entry.
type ProjectCopy struct {
	root                     ProjectFiles
	parent                   ProjectFile
	directory, name, partial string
	creation                 *reversesshfs.ProjectCreation
}

func (p ProjectFiles) BeginCopy(parent ProjectFile, directory, source string) (*ProjectCopy, error) {
	name := path.Base(source)
	if p.Readonly || !p.Active() || parent.Version == "" || p.Lookup(directory).Version != parent.Version ||
		!path.IsAbs(source) || path.Clean(source) != source || source == "/" || !utf8.ValidString(name) ||
		strings.ContainsAny(name, "\\\x00") || len(name) > 255 || !filepath.IsLocal(filepath.FromSlash(name)) {
		return nil, os.ErrPermission
	}
	partial := ".cage-" + RandomToken()[:32] + ".part"
	if len(path.Join(directory, partial)) >= 4096 || len(path.Join(directory, name)) >= 4096 {
		return nil, os.ErrInvalid
	}
	creation, err := p.Entries.ExpectCreation(path.Join(parent.relative, partial))
	if err != nil {
		return nil, err
	}
	return &ProjectCopy{p, parent, directory, name, partial, creation}, nil
}

func (c *ProjectCopy) Partial() string { return c.partial }
func (c *ProjectCopy) Close()          { c.creation.Close() }

func (c *ProjectCopy) Finish(ctx context.Context, created []byte) ([]byte, error) {
	expected := path.Join(c.directory, c.partial)
	if string(created) != expected || ctx.Err() != nil || !c.root.Active() {
		return nil, os.ErrPermission
	}
	temp := c.root.Lookup(expected)
	info := c.creation.Match(temp.Version)
	if info == nil || c.root.Lookup(c.directory).Version != c.parent.Version {
		return nil, os.ErrPermission
	}
	ext := path.Ext(c.name)
	if info.IsDir() || ext == c.name {
		ext = ""
	}
	for i := 1; i <= 1000; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := c.name
		if i > 1 {
			name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(c.name, ext), i, ext)
		}
		final := path.Join(c.directory, name)
		if len(name) > 255 || len(final) >= 4096 {
			return nil, os.ErrInvalid
		}
		err := c.root.Rename(temp, name)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return []byte(final), nil
	}
	return nil, os.ErrExist
}

type projectFileRequest struct {
	Action        string   `json:"action"`
	Paths         []string `json:"paths"`
	Version       string   `json:"version"`
	HostVersion   string   `json:"host_version"`
	Name          string   `json:"name"`
	Source        []byte   `json:"source"`
	SourceVersion string   `json:"source_version"`
	SourceMount   string   `json:"source_mount"`
}

func (in projectFileRequest) valid() bool {
	if len(in.Paths) < 1 || len(in.Paths) > 101 {
		return false
	}
	if in.Action != "copy" && (len(in.Source) != 0 || in.SourceVersion != "" || in.SourceMount != "") {
		return false
	}
	if in.Action != "rename" && in.Action != "mkdir" && in.Name != "" {
		return false
	}
	if in.Action == "list" {
		return in.Version == "" && in.HostVersion == ""
	}
	if len(in.Paths) != 1 || in.Version == "" || in.HostVersion == "" {
		return false
	}
	switch in.Action {
	case "check", "reveal":
		return true
	case "copy":
		return len(in.Source) > 0 && len(in.Source) < 4096 && in.SourceVersion != ""
	case "rename", "mkdir":
		parent := in.Paths[0]
		if in.Action == "rename" {
			parent = path.Dir(parent)
		}
		return in.Name != "" && in.Name != "." && in.Name != ".." && len(in.Name) <= 255 &&
			!strings.ContainsAny(in.Name, "/\\\x00") && len(path.Join(parent, in.Name)) < 4096
	}
	return false
}

// FileOperationError is shared by the workbench and the client gateway.
// A stale selection (412) and a name collision (409) need different remedies.
// Do not display response bodies from another machine.
func FileOperationError(w http.ResponseWriter, status int) {
	switch status {
	case http.StatusConflict:
		http.Error(w, "已存在同名文件或文件夹", status)
	case http.StatusPreconditionFailed:
		http.Error(w, "文件已移动、删除或无法访问", status)
	case http.StatusForbidden:
		http.Error(w, "没有权限执行此文件操作", status)
	case http.StatusBadRequest:
		http.Error(w, "文件位置或名称无效", status)
	default:
		http.Error(w, "文件操作未完成，请刷新目录后核对", http.StatusServiceUnavailable)
	}
}

// Only guest identifiers cross the session transport. No client absolute
// path, client selection version or proposed rename is forwarded.
func (in projectFileRequest) confirmGuest(r *http.Request, session *remotehost.Session, mount string, copy *ProjectCopy) int {
	guest := in.Paths[0]
	action := "check"
	if in.Action == "rename" {
		action = "check_rename"
	}
	command := map[string]any{"action": action, "source": []byte(guest), "source_version": in.Version, "source_mount": mount}
	if in.Action == "mkdir" {
		command = map[string]any{"action": "mkdir", "directory": []byte(guest), "directory_version": in.Version, "mount": mount, "name": in.Name}
	}
	if copy != nil {
		command = map[string]any{"action": "copy", "directory": []byte(guest), "directory_version": in.Version, "mount": mount,
			"source": in.Source, "source_version": in.SourceVersion, "source_mount": in.SourceMount, "partial": copy.Partial()}
	}
	data, _ := json.Marshal(command)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, session.Origin+"/api/file-directory", bytes.NewReader(data))
	if err != nil {
		return http.StatusServiceUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := session.Transport.RoundTrip(req)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer resp.Body.Close()
	var reply struct {
		OK      bool   `json:"ok"`
		Created []byte `json:"created"`
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&reply) != nil {
		return http.StatusServiceUnavailable
	}
	switch {
	case in.Action == "mkdir":
		reply.OK = string(reply.Created) == path.Join(guest, in.Name)
	case copy != nil:
		reply.OK = string(reply.Created) == path.Join(guest, copy.Partial())
	}
	if !reply.OK {
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
}

func (s *Endpoint) projectGrant(session *remotehost.Session, guest string) (*clientProjectGrant, ProjectFiles) {
	tail, ok := strings.CutPrefix(guest, ClientMountRoot+"/")
	if !ok || len(guest) >= 4096 {
		return nil, ProjectFiles{}
	}
	id, _, _ := strings.Cut(tail, "/")
	g := s.Remote
	g.mu.Lock()
	defer g.mu.Unlock()
	grant := g.ClientShares[id]
	if grant == nil || grant.session != session || !grant.ready || grant.grantContext == nil ||
		grant.grantContext.Err() != nil || session.Context.Err() != nil {
		return nil, ProjectFiles{}
	}
	return grant, ProjectFiles{Host: grant.Path, Guest: grant.GuestPath, Entries: grant.entries, Readonly: grant.Readonly}
}

func (s *Endpoint) clientProjectFiles(w http.ResponseWriter, r *http.Request, session *remotehost.Session) {
	if !s.approvalFromWindow(r) || RequestInitiator(r) != JobInitiatorDesktop || !session.Manifest.Capabilities["file_directory"] {
		http.Error(w, "请从本机 Cage 窗口进行文件操作", http.StatusForbidden)
		return
	}
	var input projectFileRequest
	if !ReadJSON(w, r, &input, 1<<20) {
		return
	}
	if !input.valid() {
		http.Error(w, "文件位置无效", http.StatusBadRequest)
		return
	}

	result := make(map[string]ProjectFile)
	if input.Action == "list" {
		// A page is scoped to a single export. Never re-open the project
		// root for every row or mix grants in a server-provided page.
		grant, root := s.projectGrant(session, input.Paths[0])
		if grant != nil && root.Active() {
			for _, guest := range input.Paths {
				if len(guest) >= 4096 || r.Context().Err() != nil || guest != input.Paths[0] && path.Dir(guest) != input.Paths[0] {
					continue
				}
				if file := root.Lookup(guest); file.Version != "" {
					file.Version = grant.version(guest, file.Version)
					result[guest] = file
				}
			}
			if current, _ := s.projectGrant(session, input.Paths[0]); current != grant || !root.Active() {
				clear(result)
			}
		}
		JSONReply(w, result)
		return
	}
	guest := input.Paths[0]
	grant, root := s.projectGrant(session, guest)
	if grant == nil || !root.Active() {
		FileOperationError(w, http.StatusPreconditionFailed)
		return
	}
	if root.Readonly && (input.Action == "rename" || input.Action == "mkdir" || input.Action == "copy") {
		FileOperationError(w, http.StatusForbidden)
		return
	}
	file := root.Lookup(guest)
	if file.Version == "" || grant.version(guest, file.Version) != input.HostVersion {
		FileOperationError(w, http.StatusPreconditionFailed)
		return
	}
	var copy *ProjectCopy
	if input.Action == "copy" {
		var err error
		copy, err = root.BeginCopy(file, guest, string(input.Source))
		if err != nil {
			FileOperationError(w, http.StatusForbidden)
			return
		}
		defer copy.Close()
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(grant.grantContext, cancel)
	defer stop()
	defer cancel()
	if grant.grantContext.Err() != nil {
		FileOperationError(w, http.StatusPreconditionFailed)
		return
	}
	status := input.confirmGuest(r.WithContext(ctx), session, grant.GuestPath, copy)
	if current, _ := s.projectGrant(session, guest); current != grant || ctx.Err() != nil ||
		!root.Active() || root.Lookup(guest).Version != file.Version {
		FileOperationError(w, http.StatusPreconditionFailed)
		return
	}
	if status != http.StatusOK {
		FileOperationError(w, status)
		return
	}
	switch input.Action {
	case "reveal":
		if err := OpenHostFile(file.Path, "reveal"); err != nil {
			FileOperationError(w, http.StatusPreconditionFailed)
			return
		}
	case "mkdir":
		child := path.Join(guest, input.Name)
		if root.Lookup(child).Version == "" {
			FileOperationError(w, http.StatusServiceUnavailable)
			return
		}
		JSONReply(w, map[string][]byte{"created": []byte(child)})
		return
	case "rename":
		err := root.Rename(file, input.Name)
		if errors.Is(err, os.ErrExist) {
			FileOperationError(w, http.StatusConflict)
			return
		}
		if err != nil {
			FileOperationError(w, http.StatusForbidden)
			return
		}
		JSONReply(w, map[string][]byte{"created": []byte(path.Join(path.Dir(guest), input.Name))})
		return
	case "copy":
		created, err := copy.Finish(ctx, []byte(path.Join(guest, copy.Partial())))
		if err != nil {
			FileOperationError(w, http.StatusServiceUnavailable)
			return
		}
		JSONReply(w, map[string][]byte{"created": created})
		return
	}
	file.Version = input.HostVersion
	result[guest] = file
	JSONReply(w, result)
}

func (g *clientProjectGrant) version(guest, entry string) string {
	mac := hmac.New(sha256.New, []byte(g.generation))
	_, _ = fmt.Fprintf(mac, "%s\x00%s", guest, entry)
	return hex.EncodeToString(mac.Sum(nil)[:16])
}
