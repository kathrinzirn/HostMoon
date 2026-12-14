// Command hmbuild selects module-owned source before any compiler or bundler
// runs. The original working tree is never rewritten for a filtered build.
package main

import (
	"bytes"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"hostmoon/modules"
)

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func run(dir, exe string, args ...string) error {
	c := exec.Command(exe, args...)
	c.Dir = dir
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	c.Env = append(os.Environ(), "GOWORK=off", "MAKEFLAGS=", "MFLAGS=", "MAKEOVERRIDES=")
	return c.Run()
}

func revision() string {
	if _, err := os.Stat(".git"); err != nil {
		return "source archive"
	}
	sha, err := exec.Command("git", "rev-parse", "--verify", "HEAD").Output()
	if err != nil {
		return "source archive"
	}
	id := strings.TrimSpace(string(sha))
	if exec.Command("git", "diff", "--quiet", "HEAD", "--").Run() != nil {
		id += "-modified"
	}
	return id
}

func main() {
	if err := execute(); err != nil {
		fmt.Fprintln(os.Stderr, "hmbuild:", err)
		os.Exit(1)
	}
}

func execute() error {
	if len(os.Args) < 2 {
		return fmt.Errorf("use modules, source, web, agents, server, check or release")
	}
	action := os.Args[1]
	flags := flag.NewFlagSet("hmbuild "+action, flag.ContinueOnError)
	edition := flags.String("edition", getenv("EDITION", "full"), "full or oss")
	include := flags.String("modules", os.Getenv("MODULES"), "all, none, or comma-separated component names")
	exclude := flags.String("without", os.Getenv("WITHOUT"), "comma-separated exclusions")
	out := flags.String("out", os.Getenv("HM_SOURCE_OUT"), "new directory for a source export")
	if err := flags.Parse(os.Args[2:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	s, err := resolve(*edition, *include, *exclude)
	if err != nil {
		return err
	}
	switch action {
	case "modules":
		s.list()
		return nil
	case "source", "web", "agents", "server", "check", "release":
	default:
		return fmt.Errorf("unknown target %q", action)
	}
	label := *edition
	if *exclude != "" || (*include != "" && *include != "all") {
		label += "-" + strings.ReplaceAll(s.names(false), ",", "-")
	}
	if action == "source" {
		if *out == "" {
			*out = filepath.Join(".build", "source-"+label)
		}
		return s.export(*out)
	}
	if *out != "" {
		return fmt.Errorf("OUT is reserved for the source target")
	}
	cwd := "."
	filtered := s.public || len(s.enabled) != len(s.catalog)
	if filtered {
		tmp, err := os.MkdirTemp("", "hostmoon-build-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if err = s.materialize(tmp); err != nil {
			return err
		}
		cwd = tmp
	}
	fmt.Printf("Server [%s] • Agent [%s]\n", s.names(false), s.names(true))
	version := getenv("VERSION", modules.Version)
	if !regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9a-zA-Z.\-]+)*$`).MatchString(version) {
		return fmt.Errorf("invalid VERSION %q", version)
	}
	args := []string{"-f", "build/rules.mk", action, "VERSION=" + version, "REVISION=" + revision(), "SERVER_MODULES=" + s.names(false), "AGENT_MODULES=" + s.names(true)}
	// Stage even the native release in a fresh folder. Switching branches must
	// not leave an old module's executables in the next distribution.
	if !filtered && action == "release" {
		if err := os.MkdirAll(".build", 0755); err != nil {
			return err
		}
		stage, err := os.MkdirTemp(".build", "release-")
		if err != nil {
			return err
		}
		if err = run(".", "make", append(args, "DIST_DIR="+stage+"/dist")...); err != nil {
			_ = os.RemoveAll(stage)
			return err
		}
		return installRelease(stage)
	}
	if err := run(cwd, "make", args...); err != nil {
		return err
	}
	if !filtered || action == "check" {
		return nil
	}
	target := filepath.Join(".build", label)
	if action != "release" {
		target += "-" + action
	}
	return publish(cwd, target, action)
}

func (s selection) export(dest string) error {
	dest = filepath.Clean(dest)
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("%s already exists, choose an unused OUT directory", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".source-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err = s.materialize(tmp); err != nil {
		return err
	}
	if err = os.Rename(tmp, dest); err != nil {
		return err
	}
	fmt.Printf("Source: %s [%s]\n", dest, s.names(false))
	return nil
}

// Keep non-build files from a pre-existing dist in a separate backup.
func installRelease(stage string) error {
	next, previous := filepath.Join(stage, "dist"), filepath.Join(stage, "previous")
	entries, err := os.ReadDir("dist")
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	keep := false
	if err == nil {
		for _, entry := range entries {
			if _, e := os.Stat(filepath.Join(next, entry.Name())); e != nil || !entry.Type().IsRegular() {
				keep = true
				break
			}
		}
		if err = os.Rename("dist", previous); err != nil {
			return err
		}
	}
	if err = os.Rename(next, "dist"); err != nil {
		if _, e := os.Lstat(previous); e == nil {
			if e = os.Rename(previous, "dist"); e != nil {
				return fmt.Errorf("previous release retained in %s: %w", previous, e)
			}
		}
		return err
	}
	if keep {
		fmt.Println("Previous distribution preserved:", previous)
		return nil
	}
	return os.RemoveAll(stage)
}

// Only replace an earlier build made by this tool. A live deployment tree
// with local edits or data is not a build destination.
func publish(root, dest, action string) error {
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".publish-*")
	if err != nil {
		return err
	}
	removeStage := true
	defer func() {
		if removeStage {
			_ = os.RemoveAll(stage)
		}
	}()
	next := filepath.Join(stage, "next")
	folders := []string{"dist"}
	if action == "web" {
		folders = []string{"internal/server/webembed/dist"}
	}
	if action == "release" {
		folders = append(folders, "deploy")
	}
	for _, folder := range folders {
		if err := os.CopyFS(filepath.Join(next, folder), os.DirFS(filepath.Join(root, folder))); err != nil {
			return err
		}
	}
	const marker = ".hostmoon-output"
	sig, err := inventory(next)
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(next, marker), sig, 0644); err != nil {
		return err
	}
	old := filepath.Join(stage, "previous")
	if _, err = os.Lstat(dest); err == nil {
		expected, e := os.ReadFile(filepath.Join(dest, marker))
		if e != nil {
			return fmt.Errorf("unmanaged output %s", dest)
		}
		actual, e := inventory(dest)
		if e != nil {
			return e
		}
		if !bytes.Equal(actual, expected) {
			return fmt.Errorf("build output contains local changes: %s", dest)
		}
		if err = os.Rename(dest, old); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = os.Rename(next, dest); err != nil {
		if _, e := os.Stat(old); e == nil {
			if e = os.Rename(old, dest); e != nil {
				removeStage = false
				return fmt.Errorf("previous output retained in %s: %w", old, e)
			}
		}
		return err
	}
	fmt.Println("Output:", dest)
	return nil
}

// Hash names and contents in lexical order. Refuse links and special files.
func inventory(dir string) ([]byte, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, name)
		if err != nil {
			return err
		}
		if rel == ".hostmoon-output" {
			return nil
		}
		fmt.Fprintf(h, "%s\x00", rel)
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected build file %s", name)
		}
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		defer file.Close()
		sum := sha256.New()
		if _, err = io.Copy(sum, file); err != nil {
			return err
		}
		h.Write(sum.Sum(nil))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return fmt.Appendf(nil, "%x\n", h.Sum(nil)), nil
}
