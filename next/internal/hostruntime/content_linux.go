//go:build linux

package hostruntime

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/md-riaz/NovaPanel/next/internal/control"
)

const (
	maxSiteSize = 64 << 20
	maxEntries  = 1024
	archiveMeta = ".novapanel.json"
)

type backupMeta struct{ SiteID, Domain, Workload string }

func (host *runtimeHost) workspace(id string) string {
	return filepath.Join(host.Root, "content", id)
}

func (host *runtimeHost) release(site siteState) string {
	return filepath.Join(host.workspace(site.ID), "releases", site.Release)
}

func (host *runtimeHost) backupFile(siteID, jobID string) string {
	return filepath.Join(host.Root, "backups", siteID+"-"+jobID+".tar.gz")
}

func (host *runtimeHost) prepareContent(id string) error {
	workspace := host.workspace(id)
	if _, err := os.Lstat(workspace); errors.Is(err, os.ErrNotExist) {
		stage, err := os.MkdirTemp(filepath.Dir(workspace), ".site-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		if err := writeJSON(filepath.Join(stage, ".owner"), id); err != nil {
			return err
		}
		if err := os.Chmod(stage, 0711); err != nil {
			return err
		}
		if err := os.Rename(stage, workspace); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(workspace)); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := host.checkContent(id); err != nil {
		return err
	}
	for _, dir := range []string{"releases", "logs", "challenge"} {
		if err := trustedDir(filepath.Join(workspace, dir), 0711, true); err != nil {
			return err
		}
	}
	for _, kind := range []string{"access", "error"} {
		name := filepath.Join(workspace, "logs", kind+".log")
		logfile, err := regular(name, 0, uint32(host.nginxUID))
		if errors.Is(err, os.ErrNotExist) {
			err = atomicFile(name, 0600, func(*os.File) error { return nil })
		} else if err == nil {
			logfile.Close()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (host *runtimeHost) checkContent(id string) error {
	workspace := host.workspace(id)
	if err := trustedDir(workspace, 0, false); err != nil {
		return err
	}
	var owner string
	if err := readJSON(filepath.Join(workspace, ".owner"), 128, &owner); err != nil || owner != id {
		return fmt.Errorf("site workspace ownership mismatch: %w", control.ErrConflict)
	}
	return nil
}

func (host *runtimeHost) clearSiteFiles(id string) error {
	if err := host.checkContent(id); err != nil {
		return err
	}
	workspace := host.workspace(id)
	for _, dir := range []string{"releases", "logs", "challenge", "acme", "certificates"} {
		name := filepath.Join(workspace, dir)
		if err := trustedDir(name, 0, false); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.RemoveAll(name); err != nil {
			return err
		}
	}
	return syncDir(workspace)
}

func (host *runtimeHost) stageRelease(ctx context.Context, before, after siteState, intent control.Intent, jobID string) error {
	dest := host.release(after)
	parent := filepath.Dir(dest)
	if err := trustedDir(parent, 0, false); err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err == nil {
		var staged backupMeta
		if err := trustedDir(dest, 0, false); err != nil {
			return err
		}
		if err := readJSON(filepath.Join(dest, archiveMeta), 4096, &staged); err != nil || staged != (backupMeta{after.ID, after.Domain, after.Workload}) {
			return control.ErrConflict
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	switch intent.Kind {
	case control.CreateSite:
		if err := os.WriteFile(filepath.Join(stage, "index.html"), []byte("<!doctype html><title>New site</title><h1>Site ready</h1>\n"), 0640); err != nil {
			return err
		}
	case control.PublishFile:
		if err := copyRelease(host.release(before), stage); err != nil {
			return err
		}
		name := filepath.Join(stage, filepath.FromSlash(intent.Path))
		if err := os.MkdirAll(filepath.Dir(name), 0750); err != nil {
			return err
		}
		if err := os.WriteFile(name, intent.Content, 0640); err != nil {
			return err
		}
	case control.RestoreSite:
		file, err := regular(host.backupFile(after.ID, intent.BackupID), 0)
		if errors.Is(err, os.ErrNotExist) {
			return control.ErrNotFound
		}
		if err != nil {
			return err
		}
		defer file.Close()
		if err := extractArchive(file, stage, after); err != nil {
			return err
		}
	}
	gid, err := host.ensureAccount(ctx, after, false)
	if err != nil {
		return err
	}
	if err := walkRelease(stage, func(name, _ string, info fs.FileInfo) error {
		mode := os.FileMode(0640)
		if info.IsDir() {
			mode = 0750
		}
		if err := os.Chown(name, 0, gid); err != nil {
			return err
		}
		return os.Chmod(name, mode)
	}); err != nil {
		return err
	}
	if err := run(ctx, "/usr/bin/setfacl", "-R", "-m", "u:www-data:r-X", "--", stage); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(stage, archiveMeta), backupMeta{after.ID, after.Domain, after.Workload}); err != nil {
		return err
	}
	if err := walkRelease(stage, func(name, _ string, info fs.FileInfo) error {
		if info.IsDir() {
			return syncDir(name)
		}
		file, err := regular(name, 0)
		if err != nil {
			return err
		}
		defer file.Close()
		return file.Sync()
	}); err != nil {
		return err
	}
	if err := os.Rename(stage, dest); err != nil {
		return err
	}
	return syncDir(parent)
}

func walkRelease(root string, visit func(string, string, fs.FileInfo) error) error {
	var entries int
	var total int64
	return filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if relative == archiveMeta {
			if !entry.Type().IsRegular() {
				return control.ErrConflict
			}
			return nil
		}
		if (relative != "." && !validPath(filepath.ToSlash(relative))) || (!entry.IsDir() && !entry.Type().IsRegular()) {
			return control.ErrInvalid
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		entries++
		if entry.IsDir() {
			if err := trustedDir(name, 0, false); err != nil {
				return err
			}
		} else {
			total += info.Size()
		}
		if entries > maxEntries || total > maxSiteSize {
			return control.ErrInvalid
		}
		return visit(name, relative, info)
	})
}

func copyRelease(source, dest string) error {
	return walkRelease(source, func(name, relative string, info fs.FileInfo) error {
		if relative == "." {
			return nil
		}
		target := filepath.Join(dest, relative)
		if info.IsDir() {
			return os.Mkdir(target, 0750)
		}
		file, err := regular(name, 0)
		if err != nil {
			return err
		}
		defer file.Close()
		return copyFile(target, file, info.Size())
	})
}

func copyFile(name string, source io.Reader, size int64) error {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if err != nil {
		return err
	}
	_, writeErr := io.CopyN(file, source, size)
	return errors.Join(writeErr, file.Close())
}

func (host *runtimeHost) backup(site siteState, jobID string) error {
	name := host.backupFile(site.ID, jobID)
	if file, err := regular(name, 0); err == nil {
		defer file.Close()
		return extractArchive(file, "", site)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return atomicFile(name, 0600, func(file *os.File) error { return writeArchive(file, host.release(site), site) })
}

func writeArchive(destination io.Writer, root string, site siteState) error {
	packed := gzip.NewWriter(destination)
	archive := tar.NewWriter(packed)
	meta, err := json.Marshal(backupMeta{site.ID, site.Domain, site.Workload})
	if err != nil {
		return err
	}
	if err := archive.WriteHeader(&tar.Header{Name: archiveMeta, Size: int64(len(meta)), Mode: 0600, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := archive.Write(meta); err != nil {
		return err
	}
	err = walkRelease(root, func(name, relative string, info fs.FileInfo) error {
		if relative == "." {
			return nil
		}
		entry, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		entry.Name = filepath.ToSlash(relative)
		entry.Uid, entry.Gid, entry.Uname, entry.Gname = 0, 0, "", ""
		if err := archive.WriteHeader(entry); err != nil || info.IsDir() {
			return err
		}
		file, err := regular(name, 0)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.CopyN(archive, file, info.Size())
		return err
	})
	return errors.Join(err, archive.Close(), packed.Close())
}

func extractArchive(source io.Reader, dest string, site siteState) error {
	packed, err := gzip.NewReader(io.LimitReader(source, maxSiteSize+4<<20))
	if err != nil {
		return err
	}
	defer packed.Close()
	limited := &io.LimitedReader{R: packed, N: maxSiteSize + 4<<20}
	archive := tar.NewReader(limited)
	entry, err := archive.Next()
	if err != nil || entry.Name != archiveMeta || entry.Typeflag != tar.TypeReg || entry.Size > 4096 {
		return control.ErrInvalid
	}
	var meta backupMeta
	if err := decode(archive, 4096, &meta); err != nil || meta.SiteID != site.ID || meta.Workload != site.Workload || !validDomain(meta.Domain) {
		return control.ErrInvalid
	}
	seen := map[string]byte{".": tar.TypeDir}
	var size int64
	for {
		entry, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil || len(seen) >= maxEntries || !validPath(entry.Name) || entry.Size < 0 || entry.Size > maxSiteSize-size {
			return control.ErrInvalid
		}
		if _, duplicate := seen[entry.Name]; duplicate || seen[filepath.ToSlash(filepath.Dir(entry.Name))] != tar.TypeDir {
			return control.ErrInvalid
		}
		seen[entry.Name] = entry.Typeflag
		name := filepath.Join(dest, filepath.FromSlash(entry.Name))
		switch entry.Typeflag {
		case tar.TypeDir:
			if entry.Size != 0 || entry.Linkname != "" {
				return control.ErrInvalid
			}
			if dest != "" {
				if err := os.Mkdir(name, 0750); err != nil {
					return err
				}
			}
		case tar.TypeReg:
			if entry.Linkname != "" {
				return control.ErrInvalid
			}
			size += entry.Size
			if dest != "" {
				if err := copyFile(name, archive, entry.Size); err != nil {
					return err
				}
			}
		default:
			return control.ErrInvalid
		}
	}
	if count, err := io.Copy(io.Discard, limited); count != 0 || err != nil || limited.N == 0 {
		return control.ErrInvalid
	}
	return nil
}

func readTail(name string, owner uint32) ([]string, error) {
	file, err := regular(name, 0, owner)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	const tailBytes = 16 << 10
	start := max(info.Size()-tailBytes, 0)
	data, err := io.ReadAll(io.NewSectionReader(file, start, tailBytes))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	if start > 0 {
		lines = lines[1:]
	}
	if len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}
	return lines[max(0, len(lines)-50):], nil
}
