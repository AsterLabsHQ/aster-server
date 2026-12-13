package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type mediaNode struct {
	sandbox
	outputMiB int64
}

func (n mediaNode) Prepare(dir string) error {
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(dir, "input"), 0755); err != nil {
		return err
	}
	out := filepath.Join(dir, "output")
	if err := os.Mkdir(out, 0700); err != nil {
		return err
	}
	opts := fmt.Sprintf("mode=0700,uid=65532,gid=65532,size=%dm,nr_inodes=128", n.outputMiB)
	return syscall.Mount("tmpfs", out, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, opts)
}

// Inspect only after runsc has exited and its cgroup has been drained. Only
// regular, single-link, flat, bounded files are transportable. The server
// still has to validate the recipe manifest before publishing any of them.
func (n mediaNode) Results(dir string) ([]string, error) {
	files, err := os.ReadDir(filepath.Join(dir, "output"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 || len(files) > 32 {
		return nil, errors.New("invalid output count")
	}
	var names []string
	var total int64
	for _, entry := range files {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !filenamePattern.MatchString(entry.Name()) || !info.Mode().IsRegular() ||
			info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() > n.outputMiB<<20-total {
			return nil, errors.New("unsafe or oversized result")
		}
		total += info.Size()
		names = append(names, entry.Name())
	}
	return names, nil
}

func (n mediaNode) Clean(dir string) error {
	if filepath.Dir(dir) != workDir || !attemptPattern.MatchString(filepath.Base(dir)) {
		return errors.New("invalid attempt directory")
	}
	if err := n.CleanupState(dir); err != nil {
		return err
	}
	if err := syscall.Unmount(filepath.Join(dir, "output"), 0); err != nil &&
		!errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.EINVAL) {
		return err
	}
	return os.RemoveAll(dir)
}

func (n mediaNode) recover() error {
	if err := n.Recover(); err != nil {
		return err
	}
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			return errors.New("unexpected staging entry")
		}
		if err := n.Clean(filepath.Join(workDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func run() error {
	if os.Geteuid() != 0 {
		return errors.New("dedicated media node required")
	}
	syscall.Umask(0022)
	file, err := os.Open(keyDir + "/launcher.json")
	if err != nil {
		return err
	}
	cfg, err := readConfig(file)
	file.Close()
	if err != nil {
		return err
	}
	policy, err := loadTLS(cfg.CoordinatorDNS)
	if err != nil {
		return err
	}
	if err := syscall.Access("/usr/local/bin/runsc", 1); err != nil {
		return err
	}
	for _, digest := range cfg.Recipes {
		path := filepath.Join(imageDir, digest, "rootfs", "usr/local/bin/aster-media")
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0001 == 0 {
			return errors.New("recipe image not installed")
		}
	}
	if err := os.MkdirAll(workDir, 0700); err != nil {
		return err
	}
	base, err := os.Open(workDir)
	if err != nil {
		return err
	}
	defer base.Close()
	if err := syscall.Flock(int(base.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}

	const group = "/sys/fs/cgroup/system.slice/aster-media.service"
	// The unit puts this process in manager/ so the delegated parent is empty.
	if err := os.WriteFile(group+"/cgroup.subtree_control", []byte("+cpu +memory +pids"), 0600); err != nil {
		return err
	}
	node := mediaNode{sandbox: sandbox{Cgroup: group, CPUs: cfg.CPUs, Memory: cfg.MemoryMiB << 20}, outputMiB: cfg.OutputMiB}
	if err := node.recover(); err != nil {
		return err
	}
	l := &launcher{cfg: cfg, node: node, recent: make(map[string]receipt)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.reap(ctx)
	server := &http.Server{Addr: cfg.Listen, Handler: l, TLSConfig: policy, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: cfg.timeout(), WriteTimeout: cfg.timeout(), MaxHeaderBytes: 8192, IdleTimeout: 15 * time.Second}
	log.Print("media launcher listening on ", cfg.Listen)
	return server.ListenAndServeTLS(keyDir+"/server.crt", keyDir+"/server.key")
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
