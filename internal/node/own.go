package node

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/getlynk/lynk/internal/settings"
)

// unpack writes the owner's scripts and skills from the settings to Data("own"), so that programs can use them as files:
// all of bin/ and skills/, and what lies in projects/ beside the declarations.
func (n *Node) unpack(f settings.Files) error {
	root := n.Data("own")
	want := map[string]string{}
	for p, text := range f.Data {
		top, _, _ := strings.Cut(p, "/")
		if top == "bin" || top == "skills" || top == "projects" && path.Ext(p) != ".yaml" {
			want[filepath.Join(root, filepath.FromSlash(p))] = text
		}
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if _, ok := want[p]; err != nil || d.IsDir() || ok {
			return err
		}
		return os.Remove(p)
	})
	if err != nil {
		return err
	}
	for p, text := range want {
		if have, err := os.ReadFile(p); err == nil && string(have) == text {
			continue
		}
		if err := WriteFile(p, []byte(text)); err != nil {
			return err
		}
		if strings.HasPrefix(text, "#!") {
			if err := os.Chmod(p, 0o700); err != nil {
				return err
			}
		}
	}
	return nil
}
