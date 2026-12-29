package site

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/getlynk/lynk/internal/node"
	"go.yaml.in/yaml/v3"
)

type model struct {
	Services                            map[string]object
	Networks, Secrets, Configs, Volumes map[string]object
}

// Ask Compose to resolve merges, extends and short forms, without embedding
// interpolated site values in the generated file.
func resolve(ctx context.Context, n *node.Node, s Site, src string) (model, error) {
	var doc model
	if s.Kind == "container" {
		doc.Services = map[string]object{"web": {"build": object{"context": ".", "dockerfile": s.Docker}, "env_file": []string{envFile(n, s.Name)}}}
		return doc, nil
	}
	if !filepath.IsLocal(s.Compose) {
		return doc, errors.New("use a Compose file in the upload")
	}
	file := filepath.Join(src, s.Compose)
	if err := checkIncludes(src, s.Compose, map[string]bool{}); err != nil {
		return doc, err
	}
	cmd := composeCommand(ctx, n, "--profile", "*", "-p", "lynk-"+s.Name, "--env-file", os.DevNull, "-f", file, "config", "--format", "json", "--no-env-resolution", "--no-interpolate", "--no-path-resolution", "--no-consistency")
	b, err := cmd.Output()
	if err != nil {
		return doc, commandError(n, s.Name, "config", err)
	}
	if err = json.Unmarshal(b, &doc); err != nil {
		return doc, errors.New("cannot read docker compose config")
	}
	return doc, nil
}

func checkIncludes(src, file string, seen map[string]bool) error {
	if !filepath.IsLocal(file) || strings.ContainsAny(file, "$:") {
		return errors.New("extends must use a file in the upload")
	}
	if seen[file] {
		return nil
	}
	seen[file] = true
	f, err := os.OpenInRoot(src, file)
	if err != nil {
		return err
	}
	defer f.Close()
	var raw struct {
		Include  any
		Services map[string]object
	}
	dec := yaml.NewDecoder(f)
	if dec.Decode(&raw) != nil {
		return errors.New("cannot read Compose file")
	}
	// Compose merges every document of a file. One that is not checked here could name any file on the host.
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("use one YAML document per Compose file")
	}
	if raw.Include != nil {
		return errors.New("use extends instead of include")
	}
	for _, service := range raw.Services {
		if v, ok := service["extends"].(object); ok && v["file"] != nil {
			ref := fmt.Sprint(v["file"])
			if !filepath.IsLocal(ref) {
				return errors.New("extends must stay in the upload")
			}
			if e := checkIncludes(src, filepath.Join(filepath.Dir(file), ref), seen); e != nil {
				return e
			}
		}
	}
	return nil
}

func allowed(a object, what, fields string) error {
	for field := range a {
		if !strings.HasPrefix(field, "x-") && !slices.Contains(strings.Fields(fields), field) {
			return fmt.Errorf("remove unsupported %s from %s", field, what)
		}
	}
	return nil
}
func uploaded(root, rel string) (string, error) {
	if !filepath.IsLocal(rel) || strings.ContainsAny(rel, "$:\n") {
		return "", errors.New("use a path in the uploaded folder")
	}
	return filepath.Join(root, rel), nil
}
func buildOptions(build object, src string) error {
	if err := allowed(build, "build", "context dockerfile dockerfile_inline args target labels no_cache pull shm_size platforms secrets"); err != nil {
		return err
	}
	if build["context"] != nil {
		if _, ok := build["context"].(string); !ok {
			return errors.New("use a folder for build context")
		}
	}
	dir, _ := build["context"].(string)
	if dir == "" {
		dir = "."
	}
	abs, e := uploaded(src, dir)
	if e != nil {
		return e
	}
	if v, ok := build["dockerfile"].(string); ok {
		if _, e = uploaded(src, v); e != nil {
			return e
		}
	}
	build["context"] = abs
	return nil
}

// Match the original roots by container path. A second service can use
// the same folder or a child of it at a different mount point.
func (s Site) bindPaths(binds []Folder) (map[Folder]string, map[Folder]bool, error) {
	paths := map[Folder]string{}
	bound := map[Folder]bool{}
	roots := map[string]Folder{}
	for _, b := range binds {
		if !validFolder(b) {
			return nil, nil, errors.New("use an absolute host folder")
		}
		for _, d := range s.Data {
			if d.Inside != b.Inside || d.Read && !b.Read || d.Host != b.Host && d.Host != s.BindSources[b.Host] {
				continue
			}
			for other, target := range roots {
				if other != b.Host && target.Host == d.Host {
					return nil, nil, fmt.Errorf("ambiguous --data: %s and %s would use %s", other, b.Host, d.Host)
				}
			}
			if prev, ok := roots[b.Host]; ok && prev.Host != d.Host {
				return nil, nil, fmt.Errorf("ambiguous --data for %s", b.Host)
			}
			roots[b.Host] = d
			bound[d] = true
		}
	}
	for _, b := range binds {
		var root string
		for p := range roots {
			if (b.Host == p || strings.HasPrefix(b.Host, p+"/")) && len(p) > len(root) {
				root = p
			}
		}
		d := roots[root]
		if root == "" || d.Read && !b.Read {
			for _, d := range s.Data {
				if d.Inside == b.Inside {
					return nil, nil, fmt.Errorf("Compose binds %s to %s, but --data gives %s", b.Host, b.Inside, d.Host)
				}
			}
			return nil, nil, node.Fix("data_permission", fmt.Sprintf("authorize %s with --data HOST:INSIDE[:ro]", b.Host), "lynk site publish NAME FOLDER --data HOST:INSIDE", true)
		}
		paths[b] = filepath.Join(d.Host, strings.TrimPrefix(b.Host, root))
	}
	return paths, bound, nil
}
func manifest(ctx context.Context, n *node.Node, s *Site, src, slot string) (object, error) {
	doc, err := resolve(ctx, n, *s, src)
	if err != nil {
		return nil, err
	}
	return renderManifest(n, s, src, slot, doc)
}
func renderManifest(n *node.Node, s *Site, src, slot string, doc model) (object, error) {
	out, nets := object{}, object{}
	result := object{"services": out, "networks": nets}
	for group, files := range map[string]map[string]object{"secrets": doc.Secrets, "configs": doc.Configs} {
		if len(files) == 0 {
			continue
		}
		for key, a := range files {
			rel, _ := a["file"].(string)
			path, e := uploaded(src, rel)
			if e != nil {
				return nil, fmt.Errorf("%s %s must come from a file in the upload", group, key)
			}
			files[key] = object{"file": path}
		}
		result[group] = files
	}
	for key, vol := range doc.Volumes {
		if err := allowed(vol, "volume "+key, "name"); err != nil {
			return nil, err
		}
	}
	var binds []Folder
	for _, a := range doc.Services {
		mounts, _ := a["volumes"].([]any)
		for _, raw := range mounts {
			v, _ := raw.(object)
			src, _ := v["source"].(string)
			target, _ := v["target"].(string)
			if v["type"] == "bind" && filepath.IsAbs(src) {
				binds = append(binds, Folder{src, target, v["read_only"] == true})
			}
		}
	}
	paths, bound, err := s.bindPaths(binds)
	if err != nil {
		return nil, err
	}
	for _, key := range slices.Sorted(maps.Keys(doc.Services)) {
		a := doc.Services[key]
		if a == nil || !serviceName.MatchString(key) {
			return nil, errors.New("use simple service names")
		}
		if err := allowed(a, "service "+key, "image build command entrypoint environment ports expose healthcheck depends_on restart container_name networks volumes working_dir user init stop_grace_period stop_signal mem_limit cpus pids_limit logging read_only tmpfs platform env_file labels hostname shm_size cap_add cap_drop secrets configs extra_hosts profiles"); err != nil {
			return nil, err
		}
		if strings.Contains(fmt.Sprint(a["extra_hosts"]), "host-gateway") || strings.Contains(fmt.Sprint(a["extra_hosts"]), "$") {
			return nil, errors.New("extra_hosts must not use the host gateway or variables")
		}
		caps, _ := a["cap_add"].([]any)
		for _, cap := range caps {
			if !slices.Contains(strings.Fields("CHOWN DAC_OVERRIDE FOWNER FSETID KILL SETGID SETUID SETPCAP NET_BIND_SERVICE SYS_CHROOT MKNOD AUDIT_WRITE SETFCAP"), strings.TrimPrefix(strings.ToUpper(fmt.Sprint(cap)), "CAP_")) {
				return nil, fmt.Errorf("unsupported capability on %s", key)
			}
		}
		delete(a, "container_name")
		delete(a, "ports")
		if key == s.Service {
			a["ports"] = []string{fmt.Sprintf("127.0.0.1::%d", s.Inner)}
		}
		if a["env_file"] != nil {
			a["env_file"] = []string{envFile(n, s.Name)}
		}
		if s.Salt != "" && (key == s.Service || a["env_file"] != nil) {
			appService(n, *s, a)
		}
		if build, ok := a["build"].(object); ok {
			if err := buildOptions(build, src); err != nil {
				return nil, err
			}
			a["image"] = "lynk-" + s.Name + "-" + strings.ToLower(key) + ":" + slot
		}
		networks, _ := a["networks"].(object)
		if len(networks) == 0 {
			networks = object{"default": nil}
		}
		joined := object{}
		for id, config := range networks {
			net := doc.Networks[id]
			name := id + "-" + slot
			if net == nil {
				net = object{}
			}
			if net["external"] == true {
				name = id
				if slices.Contains([]string{"host", "none", "bridge"}, fmt.Sprint(net["name"])) {
					return nil, errors.New("choose a project network")
				}
			} else {
				if err := allowed(net, "network "+id, "name driver internal attachable labels enable_ipv6 enable_ipv4 ipam"); err != nil {
					return nil, err
				}
				delete(net, "name")
			}
			nets[name] = net
			options, _ := config.(object)
			if options == nil {
				options = object{}
			}
			aliases, _ := options["aliases"].([]any)
			if !slices.Contains(aliases, any(key)) {
				options["aliases"] = append(aliases, key)
			}
			joined[name] = options
		}
		a["networks"] = joined
		a["restart"] = "on-failure"
		if a["stop_grace_period"] == nil {
			a["stop_grace_period"] = "60s"
		}
		a["security_opt"] = []string{"no-new-privileges:true"}
		if a["logging"] == nil {
			a["logging"] = object{"driver": "json-file", "options": object{"max-size": "10m", "max-file": "3"}}
		}
		for k, v := range (object{"mem_limit": "1g", "cpus": 1, "pids_limit": 512}) {
			if a[k] == nil {
				a[k] = v
			}
		}
		deps := object{}
		if v, ok := a["depends_on"].(object); ok {
			for dep, c := range v {
				deps[dep+"-"+slot] = c
			}
		}
		a["depends_on"] = deps
		mounts, _ := a["volumes"].([]any)
		for _, raw := range mounts {
			v, ok := raw.(object)
			if !ok {
				return nil, errors.New("cannot read volume")
			}
			source, _ := v["source"].(string)
			target, _ := v["target"].(string)
			switch v["type"] {
			case "volume":
				if !serviceName.MatchString(source) {
					return nil, errors.New("name each data volume")
				}
				host := n.Data("sites", s.Name, "data", source)
				delete(v, "volume")
				v["source"] = host
				v["type"] = "bind"
			case "bind":
				if !filepath.IsAbs(source) {
					path, e := uploaded(src, source)
					if e != nil {
						return nil, e
					}
					if v["read_only"] != true {
						path = managedPath(n, s.Name, "relative", source)
					}
					v["source"] = path
				} else {
					f := Folder{source, target, v["read_only"] == true}
					path := paths[f]
					if path == "" {
						return nil, errors.New("unmapped bind mount")
					}
					if err := safeMount(n, path); err != nil {
						return nil, err
					}
					v["source"] = path
				}
			case "tmpfs":
			default:
				return nil, errors.New("use bind, tmpfs or named volumes")
			}
		}
		for _, raw := range mounts {
			v := raw.(object)
			if v["type"] == "bind" {
				v["bind"] = object{"create_host_path": false}
			}
		}
		out[key+"-"+slot] = a
	}
	web, _ := out[s.Service+"-"+slot].(object)
	if web == nil {
		return nil, errors.New("choose an existing service")
	}
	for _, folder := range s.Data {
		if err := safeMount(n, folder.Host); err != nil {
			return nil, err
		}
		if bound[folder] {
			continue
		}
		mounts, _ := web["volumes"].([]any)
		web["volumes"] = append(mounts, object{"type": "bind", "bind": object{"create_host_path": false}, "source": folder.Host, "target": folder.Inside, "read_only": folder.Read})
	}
	return result, nil
}

// openFolder makes a folder that a container's own user can enter, whatever the umask. LYNK's folder above it is closed.
func openFolder(path string) error {
	e := os.Mkdir(path, 0755)
	if errors.Is(e, os.ErrNotExist) {
		if e = openFolder(filepath.Dir(path)); e == nil {
			e = os.Mkdir(path, 0755)
		}
	}
	if errors.Is(e, os.ErrExist) {
		return nil
	}
	return errors.Join(e, os.Chmod(path, 0755))
}
