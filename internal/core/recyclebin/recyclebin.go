// Package recyclebin moves episode files Pilot deletes (replaced by an
// upgrade, or deleted from the UI) into a recycle bin folder instead of
// deleting them, as in Sonarr. Files keep their series/season folders
// inside the bin, and are deleted for good after the cleanup period.
//
// With no recycle bin folder set, Delete deletes permanently, which is
// the behavior before the recycle bin existed. Recycle, used for files
// another app asked to have removed, never does: with no bin it refuses.
package recyclebin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/beacon-stack/pilot/internal/core/mediamanagement"
)

// SettingsGetter loads the media management settings, which hold the
// recycle bin folder and cleanup period.
type SettingsGetter interface {
	Get(ctx context.Context) (mediamanagement.Settings, error)
}

// Service recycles files.
type Service struct {
	mm     SettingsGetter
	logger *slog.Logger
	now    func() time.Time
	// rename is os.Rename; tests make it fail as it does across
	// filesystems, so the copy is exercised.
	rename func(oldpath, newpath string) error
}

// ErrNoBin is returned by Recycle when no recycle bin folder is set.
var ErrNoBin = errors.New("no recycle bin folder is set")

// ErrTaken is returned by Restore when something is already at the place
// the file would go back to.
var ErrTaken = errors.New("a file is already there")

// New creates a Service.
func New(mm SettingsGetter, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Service{mm: mm, logger: logger, now: time.Now, rename: os.Rename}
}

// Folder returns the recycle bin folder, or "" when none is set.
func (s *Service) Folder(ctx context.Context) (string, error) {
	st, err := s.mm.Get(ctx)
	if err != nil {
		return "", fmt.Errorf("loading recycle bin settings: %w", err)
	}
	return strings.TrimSpace(st.RecycleBinPath), nil
}

// Recycle moves the file at path into the recycle bin and returns where
// it went. Unlike Delete it never deletes: with no bin set it returns
// ErrNoBin and leaves the file alone, and a missing file is an error.
// libraryRoot (may be "") is the library the file belongs to; the file
// keeps its folders below it inside the bin.
func (s *Service) Recycle(ctx context.Context, path, libraryRoot string) (string, error) {
	bin, err := s.Folder(ctx)
	if err != nil {
		return "", err
	}
	if bin == "" {
		return "", ErrNoBin
	}
	if within(bin, path) {
		return "", fmt.Errorf("%s is already in the recycle bin", path)
	}
	return s.moveToBin(ctx, bin, path, libraryRoot)
}

// Restore moves a recycled file at binPath back to dest. It never
// replaces anything: when dest exists it returns ErrTaken and leaves both
// files alone. Missing folders above dest are created.
func (s *Service) Restore(ctx context.Context, binPath, dest string) error {
	info, err := os.Lstat(binPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not an ordinary file", binPath)
	}
	if _, err := os.Lstat(dest); err == nil {
		return ErrTaken
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // a media folder; others in the group read it
		return err
	}
	if err := s.moveNoReplace(binPath, dest); err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "restored file from the recycle bin", "from", binPath, "to", dest)
	return nil
}

// Delete removes the file at path: into the recycle bin when one is set,
// otherwise permanently. libraryRoot (may be "") is the library the file
// belongs to; the file keeps its folders below it inside the bin. It
// returns where the file went ("" when deleted permanently). A file that
// is already gone is not an error.
//
// If the settings can't be loaded the file is left alone and an error
// returned: never delete permanently when the user may have a bin set.
func (s *Service) Delete(ctx context.Context, path, libraryRoot string) (string, error) {
	st, err := s.mm.Get(ctx)
	if err != nil {
		return "", fmt.Errorf("loading recycle bin settings: %w", err)
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	bin := strings.TrimSpace(st.RecycleBinPath)
	if bin == "" || within(bin, path) {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		s.logger.InfoContext(ctx, "deleted file permanently", "path", path)
		return "", nil
	}
	return s.moveToBin(ctx, bin, path, libraryRoot)
}

// Preserve moves the file at path into the recycle bin when one is set,
// and otherwise leaves it alone. Use it just before overwriting a file:
// with no bin, the overwrite itself replaces it (atomically), and nothing
// is lost if the overwrite fails. Returns where the file went ("" when
// it was left in place).
func (s *Service) Preserve(ctx context.Context, path, libraryRoot string) (string, error) {
	st, err := s.mm.Get(ctx)
	if err != nil {
		return "", fmt.Errorf("loading recycle bin settings: %w", err)
	}
	bin := strings.TrimSpace(st.RecycleBinPath)
	if bin == "" || within(bin, path) {
		return "", nil
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return s.moveToBin(ctx, bin, path, libraryRoot)
}

func (s *Service) moveToBin(ctx context.Context, bin, path, libraryRoot string) (string, error) {
	rel := filepath.Base(path)
	if libraryRoot != "" && within(libraryRoot, path) {
		if r, err := filepath.Rel(libraryRoot, path); err == nil {
			rel = r
		}
	}
	dest := uniquePath(filepath.Join(bin, rel))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", fmt.Errorf("creating recycle bin folder: %w", err)
	}
	if err := s.move(path, dest); err != nil {
		return "", fmt.Errorf("moving %s to the recycle bin: %w", path, err)
	}
	// The cleanup period counts from when the file was recycled.
	now := s.now()
	_ = os.Chtimes(dest, now, now)
	s.logger.InfoContext(ctx, "recycled file", "path", path, "recycled_to", dest)
	return dest, nil
}

// Cleanup deletes files that have been in the recycle bin longer than
// the cleanup period, then removes folders left empty. It returns how
// many files were deleted. Nothing happens with no bin or a period of 0.
func (s *Service) Cleanup(ctx context.Context) (int, error) {
	st, err := s.mm.Get(ctx)
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(st.RecycleBinPath) == "" || st.RecycleBinCleanupDays <= 0 {
		return 0, nil
	}
	cutoff := s.now().Add(-time.Duration(st.RecycleBinCleanupDays) * 24 * time.Hour)
	return s.clear(ctx, st.RecycleBinPath, func(info fs.FileInfo) bool { return info.ModTime().Before(cutoff) })
}

// Empty deletes everything in the recycle bin. It returns how many files
// were deleted.
func (s *Service) Empty(ctx context.Context) (int, error) {
	st, err := s.mm.Get(ctx)
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(st.RecycleBinPath) == "" {
		return 0, nil
	}
	return s.clear(ctx, st.RecycleBinPath, func(fs.FileInfo) bool { return true })
}

func (s *Service) clear(ctx context.Context, bin string, del func(fs.FileInfo) bool) (int, error) {
	bin = filepath.Clean(bin)
	if _, err := os.Stat(bin); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	var dirs []string
	n := 0
	var errs []error
	walkErr := filepath.WalkDir(bin, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if d.IsDir() {
			if p != bin {
				dirs = append(dirs, p)
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if del(info) {
			// WalkDir doesn't follow symlinks, and removing a symlink
			// removes the link, not its target.
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:gosec // G122: see above
				errs = append(errs, err)
				return nil
			}
			n++
		}
		return nil
	})
	if walkErr != nil {
		errs = append(errs, walkErr)
	}
	// Deepest first, so a parent is empty by the time it is tried.
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		_ = os.Remove(d) // fails, harmlessly, when not empty
	}
	if n > 0 {
		s.logger.InfoContext(ctx, "recycle bin cleaned", "files_deleted", n)
	}
	return n, errors.Join(errs...)
}

// within reports whether p is inside (or is) dir.
func within(dir, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

// uniquePath returns p, or "name (2).ext", "name (3).ext"... when p is
// taken, so an earlier recycled file of the same name is kept.
func uniquePath(p string) string {
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return p
	}
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 2; ; i++ {
		c := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if _, err := os.Lstat(c); errors.Is(err, fs.ErrNotExist) {
			return c
		}
	}
}

// move renames src to dst, or copies and removes src when they are on
// different filesystems. The copy is made under a temporary name, and src
// is removed only once the copy is synced to disk, has src's size and is
// in place under dst; on a failed copy, src is left in place.
func (s *Service) move(src, dst string) error {
	if err := s.rename(src, dst); err == nil {
		return nil
	}
	tmp, err := copyToTemp(src, dst)
	if err != nil {
		return err
	}
	// tmp and dst are in one folder, so this is a plain rename.
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Remove(src)
}

// moveNoReplace is move that fails with ErrTaken instead of replacing
// an existing dst. A hard link is tried first, which fails when dst
// exists; where none can be made (another filesystem, or one without
// links), dst is checked just before the move.
func (s *Service) moveNoReplace(src, dst string) error {
	err := os.Link(src, dst)
	if err == nil {
		return os.Remove(src)
	}
	if errors.Is(err, fs.ErrExist) {
		return ErrTaken
	}
	if _, err := os.Lstat(dst); err == nil {
		return ErrTaken
	}
	return s.move(src, dst)
}

// copyToTemp copies src to a temporary file next to dst and returns its
// name, once the copy is synced to disk and has src's size.
func copyToTemp(src, dst string) (string, error) {
	in, err := os.Open(src) //nolint:gosec // a path Pilot chose
	if err != nil {
		return "", err
	}
	defer in.Close()
	srcInfo, err := in.Stat()
	if err != nil {
		return "", err
	}
	tmp := dst + ".pilot-tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644) //nolint:gosec // a media file; others in the group read it
	if err != nil {
		return "", err
	}
	n, err := io.Copy(out, in)
	if err == nil && n != srcInfo.Size() {
		err = fmt.Errorf("copied %d of %d bytes", n, srcInfo.Size())
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}
