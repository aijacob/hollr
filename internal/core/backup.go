package core

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// A backup is one .tar.gz with everything needed to bring Hollr back: a
// consistent copy of the database, the uploaded files and the key that
// decrypts stored credentials. It can be taken while Hollr is running.

type backupManifest struct {
	Hollr     string `json:"hollr"`
	Driver    string `json:"driver"`
	CreatedAt string `json:"created_at"`
	HasKey    bool   `json:"has_key"` // false when HOLLR_SECRET is used instead of a key file
}

const pgDumpFile = "database.dump"

// Backup writes a backup of the installation described by cfg to dest. It
// only reads from the data folder.
func Backup(ctx context.Context, cfg Config, dest string) (err error) {
	dbURL := orDefault(cfg.DatabaseURL, filepath.Join(cfg.DataDir, "hollr.db"))
	postgres := strings.HasPrefix(dbURL, "postgres://") || strings.HasPrefix(dbURL, "postgresql://")
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".hollr-backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	// The database first: files uploaded while the rest is copied are extra,
	// never missing.
	dbFile, dbName := filepath.Join(tmp, "db"), "hollr.db"
	m := backupManifest{Hollr: Version, Driver: "sqlite", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if postgres {
		m.Driver, dbName = "postgres", pgDumpFile
		if _, err := exec.LookPath("pg_dump"); err != nil {
			return errors.New("backing up Postgres needs pg_dump, from the PostgreSQL client tools, on this machine")
		}
		cmd := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--no-owner", "--file="+dbFile)
		cmd.Env = append(os.Environ(), pgEnv(dbURL)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("pg_dump: %s", strings.TrimSpace(string(out)))
		}
	} else {
		path := strings.TrimPrefix(dbURL, "sqlite://")
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("no database at %s", path)
		}
		d, err := db.Open(dbURL)
		if err != nil {
			return err
		}
		_, err = d.ExecContext(ctx, `VACUUM INTO ?`, dbFile)
		d.Close()
		if err != nil {
			return fmt.Errorf("copying the database: %w", err)
		}
	}
	key := filepath.Join(cfg.DataDir, "secret.key")
	if _, err := os.Stat(key); err == nil && cfg.Secret == "" {
		m.HasKey = true
	}

	part := dest + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // it holds the key
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(part)
		}
	}()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	mb, _ := json.MarshalIndent(m, "", "  ")
	if err = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(mb)), ModTime: time.Now()}); err != nil {
		return err
	}
	if _, err = tw.Write(mb); err != nil {
		return err
	}
	if err = addFile(tw, dbFile, dbName); err != nil {
		return err
	}
	if m.HasKey {
		if err = addFile(tw, key, "secret.key"); err != nil {
			return err
		}
	}
	root := filepath.Join(cfg.DataDir, "uploads")
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if errors.Is(werr, fs.ErrNotExist) {
			return nil // deleted while we were reading
		}
		if werr != nil || !d.Type().IsRegular() {
			return werr
		}
		rel, err := filepath.Rel(cfg.DataDir, p)
		if err != nil {
			return err
		}
		if err := addFile(tw, p, filepath.ToSlash(rel)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err = tw.Close(); err != nil {
		return err
	}
	if err = gz.Close(); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(part, dest)
}

func addFile(tw *tar.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: st.Size(), ModTime: st.ModTime()}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, st.Size())
	return err
}

// Restore unpacks a backup into an empty data folder (and, for Postgres, an
// empty database). Hollr must not be running on it.
func Restore(ctx context.Context, cfg Config, src string) error {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return err
	}
	for _, name := range []string{"hollr.db", "secret.key"} {
		if _, err := os.Stat(filepath.Join(cfg.DataDir, name)); err == nil {
			return fmt.Errorf("%s already has data (%s). Restore into an empty folder", cfg.DataDir, name)
		}
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return errors.New("this isn't a Hollr backup")
	}
	tr := tar.NewReader(gz)
	var m backupManifest
	h, err := tr.Next()
	if err != nil || h.Name != "manifest.json" || json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&m) != nil {
		return errors.New("this isn't a Hollr backup")
	}
	postgres := strings.HasPrefix(cfg.DatabaseURL, "postgres://") || strings.HasPrefix(cfg.DatabaseURL, "postgresql://")
	if (m.Driver == "postgres") != postgres {
		return fmt.Errorf("this backup is of a %s database; set -db to match", m.Driver)
	}
	if !m.HasKey && cfg.Secret == "" {
		return errors.New("this backup was made with HOLLR_SECRET set. Set the same value to restore it")
	}
	if postgres {
		if _, err := exec.LookPath("pg_restore"); err != nil {
			return errors.New("restoring Postgres needs pg_restore, from the PostgreSQL client tools, on this machine")
		}
	}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("the backup is damaged: %w", err)
		}
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(filepath.FromSlash(h.Name)) {
			return fmt.Errorf("unexpected entry %q in the backup", h.Name)
		}
		if h.Name != "hollr.db" && h.Name != "secret.key" && h.Name != pgDumpFile && !strings.HasPrefix(h.Name, "uploads/") {
			return fmt.Errorf("unexpected entry %q in the backup", h.Name)
		}
		out := filepath.Join(cfg.DataDir, filepath.FromSlash(h.Name))
		if h.Name == "hollr.db" && cfg.DatabaseURL != "" {
			out = strings.TrimPrefix(cfg.DatabaseURL, "sqlite://")
			if _, err := os.Stat(out); err == nil {
				return fmt.Errorf("%s already exists", out)
			}
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
			return err
		}
		w, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, tr)
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	if !postgres {
		return nil
	}
	dump := filepath.Join(cfg.DataDir, pgDumpFile)
	defer os.Remove(dump)
	env := pgEnv(cfg.DatabaseURL)
	name := ""
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "PGDATABASE="); ok {
			name = v
		}
	}
	cmd := exec.CommandContext(ctx, "pg_restore", "--no-owner", "--exit-on-error", "--single-transaction", "--dbname="+name, dump)
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("pg_restore: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// pgEnv passes a connection URL to the PostgreSQL tools through their
// environment variables, keeping the password off the command line.
func pgEnv(raw string) []string {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	var env []string
	set := func(k, v string) {
		if v != "" {
			env = append(env, k+"="+v)
		}
	}
	pw, _ := u.User.Password()
	set("PGHOST", u.Hostname())
	set("PGPORT", u.Port())
	set("PGUSER", u.User.Username())
	set("PGPASSWORD", pw)
	set("PGDATABASE", strings.TrimPrefix(u.Path, "/"))
	for k, name := range map[string]string{"sslmode": "PGSSLMODE", "sslrootcert": "PGSSLROOTCERT", "host": "PGHOST", "port": "PGPORT"} {
		set(name, u.Query().Get(k))
	}
	return env
}
