package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
)

// Postgres writes every change to its log before it answers. A copy of that log goes to the bucket as it is written, so no
// more than about a minute is lost with the computer, and the database can be brought back as it was at any moment since the
// oldest full copy. archive_timeout=60 closes a piece of the log each minute there was a change.
const (
	basePrefix   = "base/"
	baseSuffix   = ".tar.gz.age"
	changePrefix = "changes/"
	// changesDir is on a volume: a piece Postgres has let go of is here until the bucket has it.
	changesDir    = "/var/lib/misty/changes"
	changesSlot   = "misty_backups"
	changesFolder = "misty_changes"
)

// keepChanges copies the log for as long as ctx lasts.
func keepChanges(ctx context.Context) {
	for {
		if err := followChanges(ctx); ctx.Err() == nil {
			log.Printf("copying changes stopped: %v; going on in a moment", err)
		}
		if !waits(ctx, 10*time.Second) {
			return
		}
	}
}

func followChanges(ctx context.Context) error {
	a, err := openArchive()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(changesDir, 0o700); err != nil {
		return err
	}
	cluster, err := a.ask(ctx, "SELECT system_identifier FROM pg_control_system()")
	if err != nil {
		return err
	}
	known, err := a.ask(ctx, "SELECT count(*) FROM pg_replication_slots WHERE slot_name='"+changesSlot+"'")
	if err != nil {
		return err
	}
	if known == "0" {
		// Pieces of another database would tell the copy to go on where that one stopped.
		if err := os.RemoveAll(filepath.Join(changesDir, cluster)); err != nil {
			return err
		}
		if err := a.program(ctx, "pg_receivewal", "--create-slot", "--if-not-exists", "--slot="+changesSlot).Run(); err != nil {
			return fmt.Errorf("pg_receivewal: %w", err)
		}
	}
	folder := filepath.Join(changesDir, cluster)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	copying, stop := context.WithCancel(ctx)
	defer stop()
	receive := a.program(copying, "pg_receivewal", "--slot="+changesSlot, "--directory="+folder, "--compress=gzip", "--no-loop")
	if err := receive.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- receive.Wait() }()
	log.Print("copying changes as they are made")
	for {
		if err := a.keepPieces(ctx, cluster, folder); err != nil && ctx.Err() == nil {
			log.Printf("keep changes: %v", err)
		}
		select {
		case err := <-ended:
			return errors.Join(errors.New("pg_receivewal ended"), err)
		case <-time.After(5 * time.Second):
		}
	}
}

func (a *archive) ask(ctx context.Context, question string) (string, error) {
	out, err := a.program(ctx, "psql", "--dbname="+dbName(), "-Atc", question).Output()
	if err != nil {
		return "", fmt.Errorf("psql: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// keepPieces stores every finished piece of the log and then removes it here.
func (a *archive) keepPieces(ctx context.Context, cluster, folder string) error {
	files, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.IsDir() || strings.HasSuffix(file.Name(), ".partial") {
			continue
		}
		path, key := filepath.Join(folder, file.Name()), changePrefix+cluster+"/"+file.Name()+".age"
		// The bucket never lets a file be written twice, so one that arrived before a restart counts as stored.
		if _, err := a.client.StatObject(ctx, a.bucket, key, minio.StatObjectOptions{}); err != nil {
			if minio.ToErrorResponse(err).Code != minio.NoSuchKey {
				return err
			}
			piece, err := os.Open(path)
			if err != nil {
				return err
			}
			err = a.keep(ctx, piece, func() (string, error) { return key, nil })
			_ = piece.Close()
			if err != nil {
				return err
			}
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

// restoreFiles makes the files of a database as it was at a time, or at the last change that was kept. Postgres reads the
// changes the first time it starts on them.
func restoreFiles(ctx context.Context, folder, at string) error {
	until := time.Now()
	if at != "" {
		var err error
		if until, err = time.Parse(time.RFC3339, at); err != nil {
			return fmt.Errorf("%q is not a time such as 2026-12-30T14:05:00Z", at)
		}
	}
	if files, err := os.ReadDir(folder); err != nil {
		return err
	} else if len(files) > 0 {
		return fmt.Errorf("%s is not empty; nothing was changed", folder)
	}
	a, err := openArchive()
	if err != nil {
		return err
	}
	bases, err := backupKeys(ctx, a.client, a.bucket, basePrefix)
	if err != nil {
		return err
	}
	base, cluster := "", ""
	for _, key := range bases {
		made, of, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(key, basePrefix), baseSuffix), "_")
		if made, err := time.Parse(backupTime, made); err == nil && !made.After(until) {
			base, cluster = key, of
		}
	}
	if base == "" {
		return errors.New("no full copy is that old")
	}
	if err := a.read(ctx, base, exec.CommandContext(ctx, "tar", "-xzf", "-", "-C", folder)); err != nil {
		return err
	}
	label, err := os.ReadFile(filepath.Join(folder, "backup_label"))
	if err != nil {
		return err
	}
	_, first, _ := strings.Cut(lineAfter(string(label), "START WAL LOCATION:"), "(file ")
	first = strings.TrimSuffix(first, ")")
	if cluster == "" || first == "" {
		return errors.New("the full copy does not say where its changes begin")
	}
	if err := os.Mkdir(filepath.Join(folder, changesFolder), 0o700); err != nil {
		return err
	}
	prefix, pieces := changePrefix+cluster+"/", 0
	for object := range a.client.ListObjectsIter(ctx, a.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if object.Err != nil {
			return object.Err
		}
		name := strings.TrimSuffix(strings.TrimPrefix(object.Key, prefix), ".age")
		// Pieces arrive within minutes of their changes, so a much later one says nothing about this moment.
		if !strings.Contains(name, ".history") && (name < first || object.LastModified.After(until.Add(time.Hour))) {
			continue
		}
		file, err := os.Create(filepath.Join(folder, changesFolder, name))
		if err != nil {
			return err
		}
		write := exec.CommandContext(ctx, "cat")
		write.Stdout = file
		err = errors.Join(a.read(ctx, object.Key, write), file.Close())
		if err != nil {
			return err
		}
		pieces++
	}
	settings := "\nrestore_command = 'if test -f " + changesFolder + "/%f.gz; then gzip -dc " + changesFolder + "/%f.gz > \"%p\"; else cp " + changesFolder + "/%f \"%p\"; fi'\n" +
		"recovery_target_timeline = 'latest'\n"
	if at != "" {
		settings += "recovery_target_time = '" + until.UTC().Format("2006-01-02 15:04:05.999999") + "+00'\nrecovery_target_action = 'promote'\n"
	}
	file, err := os.OpenFile(filepath.Join(folder, "postgresql.auto.conf"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(settings)
	if err := errors.Join(err, file.Close(), os.WriteFile(filepath.Join(folder, "recovery.signal"), nil, 0o600)); err != nil {
		return err
	}
	log.Printf("made the files of %s with %d pieces of changes; start Postgres on them", strings.TrimPrefix(base, basePrefix), pieces)
	return nil
}

func lineAfter(text, label string) string {
	_, rest, _ := strings.Cut(text, label)
	line, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(line)
}

// checkChanges says when nobody has copied the log for a while. Postgres keeps what is missing, up to a limit.
func (b *pgAlertBook) checkChanges(ctx context.Context) string {
	var copied bool
	err := b.database.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_replication_slots WHERE slot_name=$1 AND active)`, changesSlot).Scan(&copied)
	if err != nil || copied {
		return ""
	}
	return "The newest changes exist only on this server. Check docker compose logs backups."
}
