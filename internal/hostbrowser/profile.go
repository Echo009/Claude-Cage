package hostbrowser

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

// Firefox passes the absolute profile path to its content processes, even
// for a relative argument or a symlink. Use the browser's own data directory.
// Only the workbench keeps the association with the workspace. A copied
// record or a reused profile number must not inherit another login.
type profileBinding struct {
	Workspace string `json:"workspace"`
	Number    int    `json:"number"`
	Owner     string `json:"owner"`
}

func profileRoot(workspace, config string) (string, error) {
	records := filepath.Join(workspace, "browsers")
	if err := host.EnsurePrivateDir(records); err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(records)
	if err != nil {
		return "", err
	}
	file := filepath.Join(records, "camoucat.json")
	profiles := filepath.Join(config, "Camoucat", "Profiles")
	if err = host.CheckPrivateFile(file); err == nil {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		var binding profileBinding
		if json.Unmarshal(data, &binding) != nil || binding.Number < 1 || binding.Owner == "" || !paths.Equal(binding.Workspace, canonical) {
			return "", errors.New("browser profile binding is invalid")
		}
		dir := filepath.Join(profiles, strconv.Itoa(binding.Number))
		owner, err := os.ReadFile(filepath.Join(dir, "owner"))
		if err != nil || string(owner) != binding.Owner {
			return "", errors.New("browser profile does not belong to this workspace")
		}
		if info, err := os.Lstat(filepath.Join(dir, "profile")); err != nil || !info.IsDir() {
			return "", errors.New("browser profile is unavailable")
		}
		return dir, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	if err = os.MkdirAll(profiles, 0700); err != nil {
		return "", err
	}
	for n := 1; ; n++ {
		dir := filepath.Join(profiles, strconv.Itoa(n))
		if err = os.Mkdir(dir, 0700); errors.Is(err, os.ErrExist) {
			continue
		} else if err != nil {
			return "", err
		}
		binding := profileBinding{Workspace: canonical, Number: n, Owner: rand.Text()}
		if err = host.EnsurePrivateDir(dir); err == nil {
			err = os.Mkdir(filepath.Join(dir, "profile"), 0700)
		}
		if err == nil {
			err = host.CreatePrivateFile(filepath.Join(dir, "owner"), []byte(binding.Owner))
		}
		if err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
		data, _ := json.Marshal(binding)
		if err = host.CreatePrivateFile(file, data); err != nil {
			// The record may already be visible if syncing the directory failed.
			if _, statErr := os.Lstat(file); errors.Is(statErr, os.ErrNotExist) {
				_ = os.RemoveAll(dir)
			}
			return "", err
		}
		return dir, nil
	}
}
