//go:build linux

package hostruntime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"time"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	"golang.org/x/sys/unix"
)

type runtimeHost struct {
	Config
	workerUID, workerGID, nginxUID int
}

func Serve(ctx context.Context, config Config) error {
	host, err := newHost(config)
	if err != nil {
		return err
	}
	lock, err := host.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	startup, cancel := context.WithTimeout(ctx, jobTimeout)
	err = host.migratePanelConfig(nginxDir)
	if err == nil {
		err = host.recoverSwitch(startup)
	}
	if err == nil {
		err = host.configurePanel(startup)
	}
	cancel()
	if err != nil {
		return err
	}
	listener, err := host.listen()
	if err != nil {
		return err
	}
	defer listener.Close()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		host.handle(ctx, conn)
	}
}

func (host *runtimeHost) listen() (*net.UnixListener, error) {
	dir := filepath.Dir(host.Socket)
	if err := trustedDir(dir, 0750, true); err != nil {
		return nil, err
	}
	if err := os.Chown(dir, 0, host.workerGID); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, os.ModeSetgid|0750); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(host.Socket); err == nil {
		stat := unix.Stat_t{}
		if err := unix.Lstat(host.Socket, &stat); err != nil || info.Mode().Type() != os.ModeSocket || stat.Uid != 0 || int(stat.Gid) != host.workerGID {
			return nil, control.ErrConflict
		}
		active, dialErr := net.DialTimeout("unix", host.Socket, time.Second)
		if dialErr == nil {
			active.Close()
			return nil, control.ErrConflict
		}
		if !errors.Is(dialErr, unix.ECONNREFUSED) {
			return nil, dialErr
		}
		if err := os.Remove(host.Socket); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: host.Socket, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chown(host.Socket, 0, host.workerGID); err != nil {
		listener.Close()
		return nil, err
	}
	if err := os.Chmod(host.Socket, 0660); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func peerUID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return -1, err
	}
	var peer *unix.Ucred
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		peer, socketErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if socketErr != nil {
		return -1, socketErr
	}
	return int(peer.Uid), nil
}

func (host *runtimeHost) handle(ctx context.Context, conn *net.UnixConn) {
	defer conn.Close()
	uid, err := peerUID(conn)
	if err != nil || uid != host.workerUID {
		return
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var input request
	err = decode(conn, maxRequest, &input)
	if err == nil {
		err = input.validate()
	}
	var outcome control.Outcome
	if err == nil {
		work, cancel := context.WithTimeout(ctx, jobTimeout)
		outcome, err = host.apply(work, input)
		cancel()
		if err != nil {
			log.Printf("job %s site %s (%s): %v", input.JobID, input.Intent.SiteID, input.Intent.Kind, err)
		}
	}
	conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	writeReply(conn, reply(outcome, err))
}

func newHost(config Config) (*runtimeHost, error) {
	if os.Geteuid() != 0 {
		return nil, control.ErrUnauthorized
	}
	if config.Root == "" {
		config.Root = "/var/lib/novapanel/runtime"
	}
	if config.Socket == "" {
		config.Socket = "/run/novapanel-runtime/host.sock"
	}
	if config.WorkerUser == "" {
		config.WorkerUser = "novapanel-worker"
	}
	if filepath.Dir(config.Socket) == "/" || config.Root == "/" || !safeAbsolute(config.Root) || !safeAbsolute(config.Socket) || filepath.Dir(config.Socket) == config.Root || len(config.Socket) > 100 {
		return nil, control.ErrInvalid
	}
	if config.PanelAddress == "" {
		config.PanelAddress = "127.0.0.1:8183"
	}
	if config.PublicAddress == "" {
		config.PublicAddress = ":80"
	}
	if config.ACMEURL == "" {
		config.ACMEURL = "https://acme-v02.api.letsencrypt.org/directory"
	}
	if err := checkNetworkConfig(config); err != nil {
		return nil, err
	}
	worker, err := user.Lookup(config.WorkerUser)
	if err != nil {
		return nil, err
	}
	workerUID, err := strconv.Atoi(worker.Uid)
	if err != nil || workerUID <= 0 {
		return nil, control.ErrInvalid
	}
	workerGID, err := strconv.Atoi(worker.Gid)
	if err != nil || workerGID <= 0 {
		return nil, control.ErrInvalid
	}
	nginx, err := user.Lookup("www-data")
	if err != nil {
		return nil, err
	}
	nginxUID, err := strconv.Atoi(nginx.Uid)
	if err != nil || nginxUID <= 0 || nginxUID == workerUID {
		return nil, control.ErrInvalid
	}
	for _, dir := range []string{"state", "jobs", "backups"} {
		if err := trustedDir(filepath.Join(config.Root, dir), 0700, true); err != nil {
			return nil, err
		}
	}
	for _, dir := range []string{"content", "fpm"} {
		if err := trustedDir(filepath.Join(config.Root, dir), 0711, true); err != nil {
			return nil, err
		}
	}
	for _, dir := range []string{nginxDir, phpDir} {
		if err := trustedDir(dir, 0, false); err != nil {
			return nil, err
		}
	}
	host := &runtimeHost{config, workerUID, workerGID, nginxUID}
	if len(host.fpmSocket("00000000000000000000000000000000")) > 100 {
		return nil, control.ErrInvalid
	}
	return host, nil
}

func (host *runtimeHost) lock() (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(host.Root, "state", "lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("host runtime already active: %w", err)
	}
	return lock, nil
}

// RecoverConfiguration prepares the shared Nginx configuration and restores
// journaled site configuration before the daemons start.
func RecoverConfiguration(config Config) error {
	host, err := newHost(config)
	if err != nil {
		return err
	}
	lock, err := host.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := host.migratePanelConfig(nginxDir); err != nil {
		return err
	}
	var pending transition
	if err := readJSON(host.pendingFile(), maxReply, &pending); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var saved siteState
	if err := readJSON(host.siteFile(pending.After.ID), maxReply, &saved); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if saved != pending.After && saved != pending.Before {
		return control.ErrConflict
	}
	nginx, fpm := host.configChanges(pending)
	forward := saved == pending.After
	return errors.Join(nginx.set(forward), fpm.set(forward))
}
