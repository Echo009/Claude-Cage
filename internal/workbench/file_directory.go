package workbench

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"al.essio.dev/pkg/shellescape"
	"github.com/lima-vm/sshocker/pkg/reversesshfs"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

//go:embed file_directory.py
var fileDirectoryScript string

// Byte slices round-trip as base64. Lossy display names must never become
// arguments to a file operation or a host path.
type fileDirectoryRequest struct {
	Action           string `json:"action"`
	Partial          string `json:"partial,omitempty"`
	Directory        []byte `json:"directory,omitempty"`
	Source           []byte `json:"source,omitempty"`
	Name             string `json:"name,omitempty"`
	Mount            string `json:"mount,omitempty"`
	SourceMount      string `json:"source_mount,omitempty"`
	DirectoryVersion string `json:"directory_version,omitempty"`
	SourceVersion    string `json:"source_version,omitempty"`
	Workspace        string `json:"workspace,omitempty"`
	Cursor           string `json:"cursor,omitempty"`
	Query            string `json:"query,omitempty"`
	Sort             string `json:"sort,omitempty"`
	Desc             bool   `json:"desc,omitempty"`
}

type directoryRoots struct {
	Projects    []string
	Transfer    string
	staging     directoryTransfer
	host        map[string]desktopclient.ProjectFiles
	generations map[string]string
	key         string
	transfer    *reversesshfs.CloudShare
}

type guestFile struct {
	Name      []byte `json:"name"`
	Kind      string `json:"kind"`
	Stamp     string `json:"stamp"`
	Protected bool   `json:"protected"`
	Size      *int64 `json:"size"`
	Modified  int64  `json:"modified"`
}

type guestDirectoryReply struct {
	Error     string      `json:"error"`
	OK        bool        `json:"ok"`
	Directory []byte      `json:"directory"`
	Stamp     string      `json:"stamp"`
	Mount     string      `json:"mount"`
	Home      []byte      `json:"home"`
	Roots     [][]byte    `json:"roots"`
	Readonly  bool        `json:"readonly"`
	Cursor    string      `json:"cursor"`
	Created   []byte      `json:"created"`
	Entries   []guestFile `json:"entries"`
}

type directoryItem struct {
	ID          []byte `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Raw         bool   `json:"raw,omitempty"`
	Kind        string `json:"kind"`
	Size        *int64 `json:"size,omitempty"`
	Modified    int64  `json:"modified,omitempty"`
	Mount       string `json:"mount,omitempty"`
	Version     string `json:"version,omitempty"`
	HostPath    string `json:"host_path,omitempty"`
	NoRename    bool   `json:"no_rename,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type directoryListing struct {
	Directory directoryItem   `json:"directory"`
	Parent    []byte          `json:"parent,omitempty"`
	Roots     []directoryItem `json:"roots"`
	Entries   []directoryItem `json:"entries"`
	Readonly  bool            `json:"readonly"`
	Cursor    string          `json:"cursor,omitempty"`
}

func validDirectoryPath(value string) bool {
	return len(value) < 4096 && path.IsAbs(value) && !strings.ContainsRune(value, 0) && path.Clean(value) == value
}

func validDirectoryName(value string) bool {
	return value != "" && len(value) <= 255 && value != "." && value != ".." && !strings.ContainsAny(value, "/\x00")
}

func (in fileDirectoryRequest) valid(host bool) bool {
	dir, src := string(in.Directory), string(in.Source)
	if dir != "" && !validDirectoryPath(dir) || src != "" && (!validDirectoryPath(src) || src == "/") || len(in.Workspace) > 4096 ||
		host && in.Action != "reveal" && in.Action != "check" || !host && in.Action == "reveal" {
		return false
	}
	if in.Partial != "" && (in.Action != "copy" || !isClientMountPath(in.Mount) || !validDirectoryName(in.Partial)) {
		return false
	}
	if in.Action == "list" {
		return src == "" && in.Name == "" && in.Mount == "" && in.SourceMount == "" && in.SourceVersion == "" && in.DirectoryVersion == "" &&
			len(in.Cursor) <= 380 && len(in.Query) <= 1024 && (dir != "" || in.Cursor == "") &&
			slices.Contains([]string{"", "name", "size", "modified", "path", "host_path"}, in.Sort)
	}
	if in.Workspace != "" || in.Cursor != "" || in.Query != "" || in.Sort != "" || in.Desc {
		return false
	}
	needsDir := in.Action == "copy" || in.Action == "mkdir"
	needsName := in.Action == "mkdir" || in.Action == "rename"
	needsSrc := in.Action != "mkdir"
	if !slices.Contains([]string{"copy", "mkdir", "rename", "check", "check_rename", "reveal"}, in.Action) ||
		needsDir != (dir != "") || needsDir != (in.DirectoryVersion != "") || needsSrc != (src != "") || needsSrc != (in.SourceVersion != "") ||
		needsName != (in.Name != "") || needsName && !validDirectoryName(in.Name) {
		return false
	}
	within := func(value, root string) bool {
		return root == "" || validDirectoryPath(root) && root != "/" && (value == root || strings.HasPrefix(value, root+"/"))
	}
	if in.Action == "mkdir" && !validDirectoryPath(path.Join(dir, in.Name)) ||
		in.Action == "rename" && !validDirectoryPath(path.Join(path.Dir(src), in.Name)) ||
		in.Action == "copy" && !validDirectoryPath(path.Join(dir, path.Base(src))) {
		return false
	}
	return within(dir, in.Mount) && within(src, in.SourceMount)
}

// The existing transfer mount belongs to the VM, not to projectShares.
// Capture its identity when the VM starts. Downloads is a guest-writable
// child, so it must never be treated as an independently trusted root.
type directoryTransfer struct {
	host, version string
}

func captureDirectoryTransfer(directory string) directoryTransfer {
	if !reversesshfs.LocalProjectPath(directory) {
		return directoryTransfer{}
	}
	files, err := reversesshfs.OpenCloudShare(directory, true)
	if err != nil {
		return directoryTransfer{}
	}
	defer files.Close()
	return directoryTransfer{directory, files.Entries.Version(".")}
}

func (s *Server) directoryRoots() (directoryRoots, error) {
	projects, err := s.projectPaths()
	if err != nil {
		return directoryRoots{}, err
	}
	roots := directoryRoots{host: map[string]desktopclient.ProjectFiles{}, generations: map[string]string{}}
	s.mu.Lock()
	roots.key = s.fileGeneration
	roots.staging = s.fileTransfer
	for _, project := range projects {
		root := path.Clean(guestPath(project))
		if !validDirectoryPath(root) || root == "/" {
			continue
		}
		if isClientMountPath(project) {
			mount := s.clientMounts[project]
			if mount == nil || !mount.live() {
				continue
			}
			roots.generations[root] = mount.generation
		} else {
			share := s.projectShares[project]
			if share == nil {
				continue
			}
			select {
			case <-share.done:
				continue
			default:
			}
			roots.host[root] = desktopclient.ProjectFiles{Host: project, Guest: root, Entries: &share.entries}
			roots.generations[root] = share.generation
		}
		roots.Projects = append(roots.Projects, root)
	}
	s.mu.Unlock()
	if roots.staging.version != "" {
		transfer := path.Clean(guestPath(roots.staging.host))
		if validDirectoryPath(transfer) && transfer != "/" {
			roots.Transfer = transfer
			roots.generations[path.Join(transfer, "Downloads")] = roots.key
		}
	}
	return roots, nil
}

// Only inspect a host root used by this operation. In particular, browsing
// the guest's home directory must not open every project on the computer.
func (roots *directoryRoots) prepare(mount string) bool {
	if mount == "" || isClientMountPath(mount) {
		return true
	}
	if roots.Transfer != "" && mount == path.Join(roots.Transfer, "Downloads") && roots.transfer == nil {
		if !reversesshfs.LocalProjectPath(roots.staging.host) {
			return false
		}
		files, err := reversesshfs.OpenCloudShare(roots.staging.host, true)
		if err != nil {
			return false
		}
		roots.transfer = files
		if files.Entries.Version(".") != roots.staging.version {
			return false
		}
		roots.host[mount] = desktopclient.ProjectFiles{Host: roots.staging.host, Guest: roots.Transfer, Entries: &files.Entries, Readonly: true}
	}
	host, ok := roots.host[mount]
	if !ok {
		return false
	}
	if host.Entries != nil && !reversesshfs.LocalProjectPath(host.Host) {
		// Keep the guest listing usable, without local operations.
		host.Entries = nil
		roots.host[mount] = host
	}
	return host.Entries == nil || host.Active()
}

func (roots *directoryRoots) close() {
	if roots.transfer != nil {
		_ = roots.transfer.Close()
	}
}

func (roots directoryRoots) mounted(reply guestDirectoryReply) []string {
	var mounted []string
	for _, value := range reply.Roots {
		root := string(value)
		if (slices.Contains(roots.Projects, root) || root == path.Join(roots.Transfer, "Downloads")) && !slices.Contains(mounted, root) {
			mounted = append(mounted, root)
		}
	}
	return mounted
}

func (roots directoryRoots) version(value, mount, stamp, hostVersion string, expires int64) string {
	if len(stamp) != 32 || roots.key == "" {
		return ""
	}
	if _, err := hex.DecodeString(stamp); err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(roots.key))
	fmt.Fprintf(mac, "directory\x00%d\x00%s\x00%s\x00%s\x00%s\x00%s", expires, value, mount, roots.generations[mount], stamp, hostVersion)
	return fmt.Sprintf("%d.%s.%x", expires, stamp, mac.Sum(nil)[:16])
}

func (roots directoryRoots) verify(value, mount, version string) (string, desktopclient.ProjectFile, bool) {
	parts := strings.Split(version, ".")
	if len(parts) != 3 || roots.key == "" || mount != "" && roots.generations[mount] == "" {
		return "", desktopclient.ProjectFile{}, false
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || expires < time.Now().Unix() {
		return "", desktopclient.ProjectFile{}, false
	}
	host := roots.host[mount].Lookup(value)
	expected := roots.version(value, mount, parts[1], host.Version, expires)
	return parts[1], host, expected != "" && hmac.Equal([]byte(expected), []byte(version))
}

func (roots directoryRoots) item(value, kind, mount, stamp string, local bool) directoryItem {
	display := strings.ToValidUTF8(value, "\uFFFD")
	item := directoryItem{ID: []byte(value), Name: path.Base(display), Path: display, Raw: !utf8.ValidString(value), Kind: kind, Mount: mount}
	if stamp != "" && (kind == "file" || kind == "directory") {
		file := roots.host[mount].Lookup(value)
		item.NoRename = mount != "" && !isClientMountPath(mount) && (file.Path == "" || file.Readonly)
		item.Version = roots.version(value, mount, stamp, file.Version, time.Now().Add(15*time.Minute).Unix())
		if local && item.Version != "" && !item.Raw {
			item.HostPath = file.Path
		}
	}
	return item
}

func (roots directoryRoots) listing(reply guestDirectoryReply, local bool) (directoryListing, error) {
	dir, home := string(reply.Directory), string(reply.Home)
	mounted := roots.mounted(reply)
	mount := reply.Mount
	invalid := errors.New("invalid guest directory")
	if !validDirectoryPath(dir) || !validDirectoryPath(home) || len(reply.Entries) > 100 || len(reply.Cursor) > 380 ||
		mount != "" && (!slices.Contains(mounted, mount) || dir != mount && !strings.HasPrefix(dir, mount+"/")) {
		return directoryListing{}, invalid
	}
	for _, root := range mounted {
		if len(root) > len(mount) && mount != "" && (dir == root || strings.HasPrefix(dir, root+"/")) {
			return directoryListing{}, invalid
		}
	}
	result := directoryListing{
		Directory: roots.item(dir, "directory", mount, reply.Stamp, local),
		Entries:   make([]directoryItem, 0, len(reply.Entries)),
		Cursor:    reply.Cursor, Readonly: reply.Readonly || (mount != "" && !isClientMountPath(mount) && (roots.host[mount].Entries == nil || roots.host[mount].Readonly)),
	}
	if result.Directory.Version == "" {
		return directoryListing{}, invalid
	}
	if dir != "/" {
		result.Parent = []byte(path.Dir(dir))
	}
	result.Roots = []directoryItem{roots.item(home, "home", "", "", false), roots.item("/", "system", "", "", false)}
	for _, root := range mounted {
		kind := "project"
		if root == path.Join(roots.Transfer, "Downloads") {
			kind = "downloads"
		}
		result.Roots = append(result.Roots, roots.item(root, kind, root, "", false))
	}
	for _, raw := range reply.Entries {
		if !validDirectoryName(string(raw.Name)) || !slices.Contains([]string{"directory", "file", "link", "other"}, raw.Kind) || raw.Size != nil && *raw.Size < 0 {
			return directoryListing{}, invalid
		}
		value := path.Join(dir, string(raw.Name))
		// A guest may already contain a name too deep for another
		// request. Keep siblings usable but don't advertise that path.
		tooLong := !validDirectoryPath(value)
		if tooLong || raw.Protected || slices.Contains(mounted, value) || value == home {
			raw.Stamp = ""
		}
		item := roots.item(value, raw.Kind, mount, raw.Stamp, local)
		item.Size, item.Modified, item.Unavailable = raw.Size, raw.Modified, tooLong
		result.Entries = append(result.Entries, item)
	}
	return result, nil
}

// Match only names already present in the guest mount table. An idle or
// detached project should not put a host path into an unrelated guest request.
// This digest is a lookup key only, never proof of an active grant.
func guestMountKey(root string) string {
	if root == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(root)))
}

// This is the entire input contract of the guest process. Neither host names
// nor the workbench's signed selection versions are part of it.
func (roots directoryRoots) guestInput(in fileDirectoryRequest, dirStamp, sourceStamp string) ([]byte, error) {
	if in.Workspace != "" {
		in.Workspace = path.Clean(guestPath(in.Workspace))
		if !slices.Contains(roots.Projects, in.Workspace) {
			in.Workspace = ""
		}
		in.Workspace = guestMountKey(in.Workspace)
	}
	used := func(root string) bool {
		return in.Action == "list" || root == in.SourceMount || root == in.Mount
	}
	projects := []string{}
	for _, root := range roots.Projects {
		if used(root) {
			projects = append(projects, guestMountKey(root))
		}
	}
	var transfer string
	if roots.Transfer != "" && used(path.Join(roots.Transfer, "Downloads")) {
		transfer = guestMountKey(roots.Transfer)
	}
	if in.Action == "check_rename" {
		in.Name = ""
	}
	in.DirectoryVersion, in.SourceVersion = "", ""
	return json.Marshal(struct {
		fileDirectoryRequest
		Projects       []string `json:"projects"`
		Transfer       string   `json:"transfer"`
		DirectoryStamp string   `json:"directory_stamp,omitempty"`
		SourceStamp    string   `json:"source_stamp,omitempty"`
	}{in, projects, transfer, dirStamp, sourceStamp})
}

func readDirectoryGuest(ctx context.Context, guest Guest, input []byte, read bool) (guestDirectoryReply, error) {
	var result guestDirectoryReply
	timeout, duration := "120s", 125*time.Second
	if read {
		timeout, duration = "12s", 15*time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	command := "exec " + shellescape.QuoteCommand([]string{"/usr/bin/timeout", "--kill-after=2s", timeout, "/usr/bin/python3", "-I", "-c", fileDirectoryScript})
	var output []byte
	var err error
	if read {
		output, _, err = guest.QuickInput(ctx, command, input, 1<<20)
	} else {
		// A separate non-replayed transport for writes. Never include guest
		// stderr or user-supplied path names in diagnostics.
		cmd := guest.Command(ctx, command)
		var buf bytes.Buffer
		cmd.Stdin = bytes.NewReader(input)
		cmd.Stdout = &boundedStatusWriter{buffer: &buf, remaining: 64 << 10}
		cmd.WaitDelay = 2 * time.Second
		err = cmd.Run()
		output = buf.Bytes()
	}
	if err != nil {
		return result, err
	}
	err = json.Unmarshal(output, &result)
	return result, err
}

func (s *Server) fileDirectory(w http.ResponseWriter, r *http.Request) {
	hostAction := r.URL.Path == "/api/file-directory/host"
	local := s.hasTrustedView(r) && !s.endpoint().HasRemoteDesktopView(r)
	if !s.hasPluginControlView(r) || desktopclient.RequestInitiator(r) != desktopclient.JobInitiatorDesktop || s.pairedPhoneRoom(r) != nil || hostAction && !local {
		http.Error(w, "请从本机 Cage 窗口进行文件操作", http.StatusForbidden)
		return
	}
	var in fileDirectoryRequest
	if !readJSON(w, r, &in, 32<<10) {
		return
	}
	if !in.valid(hostAction) {
		desktopclient.FileOperationError(w, http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	ready := s.ready && !s.closing
	s.mu.Unlock()
	if !ready {
		http.Error(w, "环境尚未就绪，请稍后重试", http.StatusServiceUnavailable)
		return
	}
	roots, err := s.directoryRoots()
	if err != nil {
		http.Error(w, "无法读取项目列表，请检查项目配置", http.StatusServiceUnavailable)
		return
	}
	s.serveDirectory(w, r, in, roots, s.link(), local, hostAction)
}

// Check the environment and all participating exports under the same lock.
// Empty mounts and the download area share the environment's lifetime.
func (s *Server) directoryLifetimes(roots directoryRoots, mounts ...string) []context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready || s.closing || s.fileContext == nil || s.fileContext.Err() != nil || roots.key == "" || s.fileGeneration != roots.key {
		return nil
	}
	lives := []context.Context{s.fileContext}
	for _, mount := range slices.Compact(mounts) {
		if mount == "" {
			continue
		}
		generation := roots.generations[mount]
		if generation == "" {
			return nil
		}
		if roots.Transfer != "" && mount == path.Join(roots.Transfer, "Downloads") && generation == roots.key {
			continue
		}
		if isClientMountPath(mount) {
			grant := s.clientMounts[mount]
			if grant == nil || !grant.live() || grant.generation != generation {
				return nil
			}
			lives = append(lives, grant.ctx)
		} else {
			share := s.projectShares[roots.host[mount].Host]
			if share == nil || share.ctx == nil || share.ctx.Err() != nil || share.generation != generation {
				return nil
			}
			lives = append(lives, share.ctx)
		}
	}
	return lives
}

// Stop an in-flight SSH operation when either export is revoked.
func (s *Server) directoryContext(parent context.Context, roots directoryRoots, in fileDirectoryRequest) (context.Context, context.CancelFunc, bool) {
	lives := s.directoryLifetimes(roots, in.Mount, in.SourceMount)
	if lives == nil {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	stops := make([]func() bool, len(lives))
	for i, life := range lives {
		stops[i] = context.AfterFunc(life, cancel)
	}
	return ctx, func() {
		for _, stop := range stops {
			stop()
		}
		cancel()
	}, true
}

func (s *Server) serveDirectory(w http.ResponseWriter, r *http.Request, in fileDirectoryRequest, roots directoryRoots, guest Guest, local, hostAction bool) {
	fail := func(status int) { desktopclient.FileOperationError(w, status) }
	defer roots.close()
	if !roots.prepare(in.Mount) || in.SourceMount != in.Mount && !roots.prepare(in.SourceMount) {
		fail(http.StatusPreconditionFailed)
		return
	}
	var dirStamp, sourceStamp string
	var file, parent desktopclient.ProjectFile
	var ok bool
	if in.DirectoryVersion != "" {
		dirStamp, parent, ok = roots.verify(string(in.Directory), in.Mount, in.DirectoryVersion)
		if !ok {
			fail(http.StatusPreconditionFailed)
			return
		}
	}
	if in.Mount != "" && !isClientMountPath(in.Mount) && (parent.Path == "" || parent.Readonly) {
		fail(http.StatusForbidden)
		return
	}
	if in.SourceVersion != "" {
		sourceStamp, file, ok = roots.verify(string(in.Source), in.SourceMount, in.SourceVersion)
		if !ok {
			fail(http.StatusPreconditionFailed)
			return
		}
	}
	var pending *desktopclient.ProjectCopy
	if in.Action == "copy" && in.Mount != "" {
		if isClientMountPath(in.Mount) {
			if local || in.Partial == "" {
				fail(http.StatusPreconditionFailed)
				return
			}
		} else {
			var err error
			pending, err = roots.host[in.Mount].BeginCopy(parent, string(in.Directory), string(in.Source))
			if err != nil {
				fail(http.StatusPreconditionFailed)
				return
			}
			defer pending.Close()
			in.Partial = pending.Partial()
		}
	}
	reveal := in.Action == "reveal"
	sharedRename := in.Action == "rename" && in.SourceMount != ""
	root := roots.host[in.SourceMount]
	if (hostAction || sharedRename) && (file.Path == "" || !root.Active()) {
		fail(http.StatusPreconditionFailed)
		return
	}
	if sharedRename {
		in.Action = "check_rename"
	} else if hostAction && in.Action == "reveal" {
		in.Action = "check"
	}
	input, err := roots.guestInput(in, dirStamp, sourceStamp)
	if err != nil {
		fail(http.StatusServiceUnavailable)
		return
	}
	read := in.Action == "list" || in.Action == "check" || in.Action == "check_rename"
	ctx, cancel, current := s.directoryContext(r.Context(), roots, in)
	if !current {
		fail(http.StatusPreconditionFailed)
		return
	}
	defer cancel()
	reply, err := readDirectoryGuest(ctx, guest, input, read)
	if err != nil || ctx.Err() != nil {
		fail(http.StatusServiceUnavailable)
		return
	}
	if ctx.Err() != nil || s.directoryLifetimes(roots, in.Mount, in.SourceMount, reply.Mount) == nil {
		if read {
			fail(http.StatusPreconditionFailed)
		} else {
			fail(http.StatusServiceUnavailable)
		}
		return
	}
	switch reply.Error {
	case "exists":
		fail(http.StatusConflict)
	case "missing":
		fail(http.StatusPreconditionFailed)
	case "denied":
		fail(http.StatusForbidden)
	case "invalid":
		fail(http.StatusBadRequest)
	case "":
		switch {
		case in.Action == "list":
			if !roots.prepare(reply.Mount) {
				fail(http.StatusPreconditionFailed)
				return
			}
			result, err := roots.listing(reply, local)
			if err != nil {
				fail(http.StatusServiceUnavailable)
				return
			}
			if active, present := roots.host[reply.Mount]; present && active.Entries != nil && !active.Active() {
				fail(http.StatusPreconditionFailed)
				return
			}
			jsonReply(w, result)
		case pending != nil:
			created, err := pending.Finish(ctx, reply.Created)
			if err != nil {
				fail(http.StatusServiceUnavailable)
				return
			}
			jsonReply(w, map[string][]byte{"created": created})
		case read && !reply.OK:
			fail(http.StatusServiceUnavailable)
		case sharedRename:
			if err := root.Rename(file, in.Name); err != nil {
				if errors.Is(err, os.ErrExist) {
					fail(http.StatusConflict)
				} else {
					fail(http.StatusForbidden)
				}
				return
			}
			jsonReply(w, map[string][]byte{"created": []byte(path.Join(path.Dir(string(in.Source)), in.Name))})
		case hostAction:
			if !root.Active() || root.Lookup(string(in.Source)).Version != file.Version {
				fail(http.StatusPreconditionFailed)
				return
			}
			if reveal && desktopclient.OpenHostFile(file.Path, "reveal") != nil {
				fail(http.StatusPreconditionFailed)
				return
			}
			jsonReply(w, map[string]string{"path": file.Path})
		case read:
			jsonReply(w, map[string]bool{"ok": true})
		default:
			if !validDirectoryPath(string(reply.Created)) {
				fail(http.StatusServiceUnavailable)
				return
			}
			jsonReply(w, map[string][]byte{"created": reply.Created})
		}
	default:
		fail(http.StatusServiceUnavailable)
	}
}
