package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	runscPath        = "/usr/local/bin/runsc"
	mediaGroupPrefix = "aster-media-"
	probeGroup       = mediaGroupPrefix + "probe"
)

type sandbox struct {
	Cgroup string
	CPUs   int
	Memory int64
}

// Recover runs under the launcher's exclusive node lock, before accepting work.
// Only our own children may be killed. Never recurse through a delegated tree.
func (s sandbox) Recover() error {
	if os.Geteuid() != 0 {
		return errors.New("media launcher requires root")
	}
	if err := s.checkParent(); err != nil {
		return err
	}
	dirs, err := os.ReadDir(s.Cgroup)
	if err != nil {
		return err
	}
	var cleanup error
	for _, d := range dirs {
		if d.IsDir() && ownedGroup(d.Name()) {
			cleanup = errors.Join(cleanup, removeGroup(filepath.Join(s.Cgroup, d.Name())))
		}
	}
	if cleanup != nil {
		return cleanup
	}

	// Exercise controller writes, clone3(CLONE_INTO_CGROUP), runtime flags
	// and cgroup.kill on this host. Never fall back to an unconfined exec.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.execute(ctx, probeGroup, "", "--version")
}

func ownedGroup(name string) bool {
	id, prefixed := strings.CutPrefix(name, mediaGroupPrefix)
	return name == probeGroup || (prefixed && attemptPattern.MatchString(id))
}

// CleanupGroup is also called before releasing a staging slot. In particular,
// a failed kill must be retried before unmounting or accepting another job.
func (s sandbox) CleanupGroup(id string) error {
	if !attemptPattern.MatchString(id) {
		return errors.New("invalid attempt ID")
	}
	if err := s.checkParent(); err != nil {
		return err
	}
	path := filepath.Join(s.Cgroup, mediaGroupPrefix+id)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("unexpected media cgroup entry")
	}
	return removeGroup(path)
}

// CleanupState is shared by normal completion, cancellation and restart.
// Never unmount a live sandbox's namespace or follow a substituted path.
func (s sandbox) CleanupState(dir string) error {
	if filepath.Clean(dir) != dir || filepath.Dir(dir) != workDir {
		return errors.New("invalid media state directory")
	}
	if err := s.CleanupGroup(filepath.Base(dir)); err != nil {
		return err
	}
	return removeRuntimeState(dir)
}

// runsc can pin its empty network namespace even after the last task exits.
// Only this exact nsfs file belongs to us. A busy mount keeps the slot held.
func removeRuntimeState(dir string) error {
	state := filepath.Join(dir, "state")
	for _, path := range []string{dir, state} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("unsafe media state path")
		}
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	mounted, err := nullNetMount(state, string(mounts))
	if err != nil {
		return err
	}
	if mounted {
		const umountNoFollow = 8 // Linux UMOUNT_NOFOLLOW
		err := syscall.Unmount(filepath.Join(state, "null-netns"), umountNoFollow)
		if err != nil && !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.EINVAL) {
			return err
		}
	}
	return os.RemoveAll(state)
}

// The configured workDir and validated attempt IDs never need mountinfo
// escaping. Reject unexpected mounts before recursively removing state files.
func nullNetMount(state, mounts string) (bool, error) {
	found := false
	for line := range strings.SplitSeq(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || (fields[4] != state && !strings.HasPrefix(fields[4], state+"/")) {
			continue
		}
		_, fs, ok := strings.Cut(line, " - ")
		if found || fields[4] != state+"/null-netns" || !ok || !strings.HasPrefix(fs, "nsfs ") {
			return false, errors.New("unexpected mount in media runtime state")
		}
		found = true
	}
	return found, nil
}

func (s sandbox) checkParent() error {
	if !filepath.IsAbs(s.Cgroup) || filepath.Clean(s.Cgroup) != s.Cgroup {
		return errors.New("expected an absolute cgroup path")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(s.Cgroup, &fs); err != nil {
		return err
	}
	const cgroup2 = 0x63677270
	if fs.Type != cgroup2 {
		return errors.New("media launcher requires cgroup v2")
	}
	procs, err := os.ReadFile(filepath.Join(s.Cgroup, "cgroup.procs"))
	if err != nil {
		return err
	}
	if len(procs) != 0 {
		return errors.New("launcher must run outside the delegated cgroup")
	}
	data, err := os.ReadFile(filepath.Join(s.Cgroup, "cgroup.subtree_control"))
	if err != nil {
		return err
	}
	controllers := strings.Fields(string(data))
	for _, name := range []string{"cpu", "memory", "pids"} {
		if !slices.Contains(controllers, name) {
			return fmt.Errorf("missing cgroup controller %s", name)
		}
	}
	return nil
}

func (s sandbox) Run(ctx context.Context, dir, rootfs, recipeID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := filepath.Base(dir)
	if dir != filepath.Join(workDir, id) || !attemptPattern.MatchString(id) || !recipePattern.MatchString(recipeID) {
		return errors.New("invalid media attempt or recipe")
	}
	if err := s.checkParent(); err != nil {
		return err
	}
	if err := writeBundle(dir, rootfs, recipeID); err != nil {
		return err
	}
	state := filepath.Join(dir, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		return err
	}
	err := s.execute(ctx, mediaGroupPrefix+id, dir, "--root="+state, "run", id)
	return errors.Join(err, s.CleanupState(dir))
}

// dir is a private, root-owned attempt directory. rootfs is the provisioned,
// digest-pinned image. Neither path nor a command is taken from the API.
func writeBundle(dir, rootfs, recipe string) error {
	input, output := filepath.Join(dir, "input"), filepath.Join(dir, "output")
	for _, path := range []string{dir, rootfs, input, output} {
		if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
			return errors.New("invalid bundle path")
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("bundle requires real directories")
		}
	}
	entries, err := os.ReadDir(input)
	if err != nil {
		return err
	}
	if len(entries) != 1 || entries[0].Name() != "source" || !entries[0].Type().IsRegular() {
		return errors.New("expected exactly one input file named source")
	}
	entries, err = os.ReadDir(output)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return errors.New("media output directory must be empty")
	}

	type object = map[string]any
	config := object{
		"ociVersion": "1.0.2",
		"root":       object{"path": rootfs, "readonly": true},
		"process": object{
			"user":            object{"uid": 65532, "gid": 65532},
			"args":            []string{"/usr/local/bin/aster-media", recipe},
			"cwd":             "/",
			"env":             []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp"},
			"noNewPrivileges": true,
			"capabilities": object{
				"bounding": []string{}, "effective": []string{}, "inheritable": []string{},
				"permitted": []string{}, "ambient": []string{},
			},
			"rlimits": []object{
				{"type": "RLIMIT_NOFILE", "soft": 128, "hard": 128},
				{"type": "RLIMIT_NPROC", "soft": 64, "hard": 64},
				{"type": "RLIMIT_CORE", "soft": 0, "hard": 0},
			},
		},
		"linux": object{
			"namespaces": []object{{"type": "pid"}, {"type": "mount"}, {"type": "ipc"}, {"type": "uts"}, {"type": "network"}},
		},
		"mounts": []object{
			{"destination": "/proc", "type": "proc", "source": "proc", "options": []string{"nosuid", "nodev", "noexec"}},
			{"destination": "/input", "type": "bind", "source": input, "options": []string{"bind", "ro", "nosuid", "nodev", "noexec"}},
			{"destination": "/output", "type": "bind", "source": output, "options": []string{"bind", "rw", "nosuid", "nodev", "noexec"}},
			{"destination": "/tmp", "type": "tmpfs", "source": "tmpfs", "options": []string{"nosuid", "nodev", "noexec", "mode=1777", "size=268435456"}},
		},
	}
	f, err := os.OpenFile(filepath.Join(dir, "config.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(f).Encode(config), f.Close())
}

// Write only existing kernel controller files. A missing control is fatal.
func setControl(group, name, value string) error {
	f, err := os.OpenFile(filepath.Join(group, name), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	return errors.Join(err, f.Close())
}

func (s sandbox) limit(group string) error {
	if s.CPUs <= 0 || int64(s.CPUs) > (1<<63-1)/100000 || s.Memory <= 0 {
		return errors.New("invalid media resource limits")
	}
	for _, setting := range [][2]string{
		{"cpu.max", fmt.Sprintf("%d 100000", int64(s.CPUs)*100000)},
		{"memory.max", strconv.FormatInt(s.Memory, 10)},
		{"memory.swap.max", "0"},
		{"memory.oom.group", "1"},
		{"pids.max", "256"}, // Includes the Go runtime, gofer and systrap threads.
	} {
		if err := setControl(group, setting[0], setting[1]); err != nil {
			return err
		}
	}
	return nil
}

func (s sandbox) execute(ctx context.Context, name, dir string, args ...string) (result error) {
	group := filepath.Join(s.Cgroup, name)
	if err := os.Mkdir(group, 0755); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, removeGroup(group)) }()
	if err := s.limit(group); err != nil {
		return err
	}
	fd, err := os.Open(group)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, fd.Close()) }()

	cmd := s.command(ctx, fd, dir, args...)
	err = cmd.Run()
	return errors.Join(err, ctx.Err())
}

func (s sandbox) command(ctx context.Context, fd *os.File, dir string, args ...string) *exec.Cmd {
	flags := []string{"--platform=systrap", "--network=none", "--ignore-cgroups", "--directfs=false", "--overlay2=none"}
	cmd := exec.CommandContext(ctx, runscPath, append(flags, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "GOMAXPROCS=" + strconv.Itoa(s.CPUs)}
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(fd.Fd())}
	cmd.Cancel = func() error {
		if err := setControl(fd.Name(), "cgroup.kill", "1"); err != nil {
			// Unblock Wait even when the controller fails. removeGroup must
			// still kill all descendants and report a failure to the caller.
			return errors.Join(err, cmd.Process.Kill())
		}
		return nil
	}
	return cmd
}

func removeGroup(group string) error {
	if err := setControl(group, "cgroup.kill", "1"); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(filepath.Join(group, "cgroup.events"))
		if err != nil {
			return err
		}
		lines := strings.Split(string(data), "\n")
		if slices.Contains(lines, "populated 0") {
			return os.Remove(group)
		}
		if !slices.Contains(lines, "populated 1") {
			return errors.New("missing populated status in cgroup.events")
		}
		if time.Now().After(deadline) {
			return errors.New("media cgroup still populated after kill")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
