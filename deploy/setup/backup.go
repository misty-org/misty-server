package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/misty-org/misty-server/internal/platform/config"
)

const (
	backupPrefix = "misty/"
	backupHour   = 3
	backupTime   = "2006-01-02T15-04-05Z"
)

var backupResponseChecksums = []minio.ChecksumType{
	minio.ChecksumCRC64NVME,
	minio.ChecksumCRC32,
	minio.ChecksumCRC32C,
	minio.ChecksumSHA256,
	minio.ChecksumSHA1,
	minio.ChecksumSHA512,
	minio.ChecksumMD5,
	minio.ChecksumXXHash64,
	minio.ChecksumXXHash3,
	minio.ChecksumXXHash128,
}

func backupClient(store *Store) (*minio.Core, string, error) {
	bucket, endpoint := resourceNames(config.Getenv("MISTY_URL")).BackupBucket, store.Get("R2_ENDPOINT")
	if strings.TrimSpace(config.Getenv("MISTY_URL")) == "" {
		bucket = ""
	}
	access, secret := store.Get("MISTY_BACKUP_R2_ACCESS_KEY"), store.Get("MISTY_BACKUP_R2_SECRET_KEY")
	if bucket == "" || endpoint == "" || access == "" || secret == "" {
		return nil, "", errors.New("the backup bucket is not provisioned yet; the setup service must run first")
	}
	parsed, err := url.Parse(strings.TrimRight(endpoint, "/"))
	if err != nil || parsed.Host == "" {
		return nil, "", fmt.Errorf("the R2 endpoint %q is not a URL", endpoint)
	}
	client, err := minio.NewCore(parsed.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(access, secret, ""),
		Secure:       parsed.Scheme == "https",
		Region:       "auto",
		BucketLookup: minio.BucketLookupPath,
		MaxRetries:   3,
	})
	if err != nil {
		return nil, "", err
	}
	return client, bucket, nil
}

// runBackups keeps a copy of every change outside this computer, and a full copy each night. With now it makes only the
// full copy, for a scheduler that starts it each night.
func runBackups(ctx context.Context, now bool) error {
	if now {
		return backupOnce(ctx)
	}
	go keepChanges(ctx)
	for {
		next := nextBackup(time.Now().UTC())
		log.Printf("next backup at %s", next.Format(time.RFC3339))
		if !waits(ctx, time.Until(next)) {
			return nil
		}
		if err := backupOnce(ctx); err != nil {
			log.Printf("backup failed: %v; retrying in an hour", err)
			if !waits(ctx, time.Hour) {
				return nil
			}
			if err := backupOnce(ctx); err != nil {
				log.Printf("backup failed again: %v", err)
			}
		}
	}
}

// waits answers false when ctx ends first.
func waits(ctx context.Context, wait time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(wait):
		return true
	}
}

func nextBackup(now time.Time) time.Time {
	next := time.Date(now.Year(), now.Month(), now.Day(), backupHour, 0, 0, 0, time.UTC)
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next
}

// archive is the locked bucket every backup goes to. All of them are encrypted before they leave this computer.
type archive struct {
	client    *minio.Core
	bucket    string
	recipient string
	password  string
}

func openArchive() (*archive, error) {
	store, err := openStore(secretsDir)
	if err != nil {
		return nil, err
	}
	client, bucket, err := backupClient(store)
	if err != nil {
		return nil, err
	}
	recipient := store.Get("MISTY_BACKUP_AGE_RECIPIENT")
	if recipient == "" {
		return nil, errors.New("the backup key is missing")
	}
	return &archive{client: client, bucket: bucket, recipient: recipient, password: store.Get("DB_MIGRATION_PASSWORD")}, nil
}

// program is one of Postgres's own, signed in as the superuser.
func (a *archive) program(ctx context.Context, name string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, name, append(args, "--host="+dbHost, "--username="+dbSuperuser())...)
	command.Env = append(os.Environ(), "PGPASSWORD="+a.password)
	command.Stderr = os.Stderr
	return command
}

func backupOnce(ctx context.Context) error {
	a, err := openArchive()
	if err != nil {
		return err
	}
	// The dump can be read into any version of Postgres. The copy of its files is where the kept changes go on from.
	if err := a.keepOutput(ctx, a.program(ctx, "pg_dump", "--format=custom", "--dbname="+dbName()), func() string {
		return backupPrefix + time.Now().UTC().Format(backupTime) + ".dump.age"
	}); err != nil {
		return err
	}
	// A database's own number keeps a new one from ever going on with the changes of the one before.
	cluster, err := a.ask(ctx, "SELECT system_identifier FROM pg_control_system()")
	if err != nil {
		return err
	}
	return a.keepOutput(ctx, a.program(ctx, "pg_basebackup", "--pgdata=-", "--format=tar", "--gzip", "--wal-method=none", "--checkpoint=fast"), func() string {
		return basePrefix + time.Now().UTC().Format(backupTime) + "_" + cluster + baseSuffix
	})
}

// keepOutput stores what a program writes under the key it has once the program is done.
func (a *archive) keepOutput(ctx context.Context, program *exec.Cmd, key func() string) error {
	pipe, err := program.StdoutPipe()
	if err != nil {
		return err
	}
	if err := program.Start(); err != nil {
		return err
	}
	return a.keep(ctx, pipe, func() (string, error) {
		if err := program.Wait(); err != nil {
			return "", fmt.Errorf("%s: %w", program.Args[0], err)
		}
		return key(), nil
	})
}

// keep encrypts all of from and stores it. done says under which key, or why what was read is no good.
func (a *archive) keep(ctx context.Context, from io.Reader, done func() (string, error)) error {
	file, err := os.CreateTemp("", "misty-backup-*.age")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	encrypt := exec.CommandContext(ctx, "age", "--encrypt", "--recipient", a.recipient)
	encrypt.Stdin, encrypt.Stdout, encrypt.Stderr = from, file, os.Stderr
	encryptErr := encrypt.Run()
	key, err := done()
	if err != nil {
		return err
	}
	if encryptErr != nil {
		return fmt.Errorf("age: %w", encryptErr)
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	checksum := minio.ChecksumCRC32.Hasher()
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(checksum, file); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := a.client.PutObject(ctx, a.bucket, key, file, info.Size(), "", "", minio.PutObjectOptions{
		UserMetadata:         map[string]string{minio.ChecksumCRC32.Key(): base64.StdEncoding.EncodeToString(checksum.Sum(nil))},
		DisableContentSha256: true,
	}); err != nil {
		return fmt.Errorf("upload %s: %w", key, err)
	}
	log.Printf("backed up %s (%d bytes)", key, info.Size())
	return nil
}

// read runs program with the decrypted backup as its input.
func (a *archive) read(ctx context.Context, key string, program *exec.Cmd) error {
	options := minio.GetObjectOptions{}
	options.Set("x-amz-checksum-mode", "ENABLED")
	body, _, header, err := a.client.GetObject(ctx, a.bucket, key, options)
	if err != nil {
		return fmt.Errorf("download %s: %w", key, err)
	}
	defer body.Close()
	decrypt := exec.CommandContext(ctx, "age", "--decrypt", "--identity", secretsDir+"/"+privateFiles["MISTY_BACKUP_AGE_IDENTITY"])
	decrypt.Stdin, decrypt.Stderr = verifiedBackupBody(body, header), os.Stderr
	if program.Stdin, err = decrypt.StdoutPipe(); err != nil {
		return err
	}
	if err := program.Start(); err != nil {
		return err
	}
	if err := decrypt.Run(); err != nil {
		_ = program.Wait()
		return fmt.Errorf("age: %w", err)
	}
	if err := program.Wait(); err != nil {
		return fmt.Errorf("%s: %w", program.Args[0], err)
	}
	return nil
}

func backupKeys(ctx context.Context, client *minio.Core, bucket, prefix string) ([]string, error) {
	var keys []string
	fetchOwner := false
	for object := range client.ListObjectsIter(ctx, bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true, FetchOwner: &fetchOwner}) {
		if object.Err != nil {
			return nil, object.Err
		}
		keys = append(keys, object.Key)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Strings(keys)
	return keys, nil
}

func verifiedBackupBody(body io.ReadCloser, header http.Header) io.ReadCloser {
	var algorithm minio.ChecksumType
	expected := ""
	for _, candidate := range backupResponseChecksums {
		if value := header.Get(candidate.Key()); value != "" {
			algorithm, expected = candidate, value
		}
	}
	if expected == "" || strings.Contains(expected, "-") {
		return body
	}
	return &backupChecksumReader{ReadCloser: body, hash: algorithm.Hasher(), algorithm: algorithm, expected: expected}
}

type backupChecksumReader struct {
	io.ReadCloser
	hash      hash.Hash
	algorithm minio.ChecksumType
	expected  string
}

func (reader *backupChecksumReader) Read(p []byte) (int, error) {
	n, err := reader.ReadCloser.Read(p)
	reader.hash.Write(p[:n])
	if err == io.EOF {
		actual := base64.StdEncoding.EncodeToString(reader.hash.Sum(nil))
		if !strings.EqualFold(reader.expected, actual) {
			return n, fmt.Errorf("checksum did not match: algorithm %s, expect %s, actual %s", reader.algorithm, reader.expected, actual)
		}
	}
	return n, err
}

func listBackups(ctx context.Context) error {
	a, err := openArchive()
	if err != nil {
		return err
	}
	keys, err := backupKeys(ctx, a.client, a.bucket, backupPrefix)
	if err != nil {
		return err
	}
	for _, key := range keys {
		fmt.Println(strings.TrimPrefix(key, backupPrefix))
	}
	return nil
}

func restoreBackup(ctx context.Context, name string) error {
	a, err := openArchive()
	if err != nil {
		return err
	}
	key := backupPrefix + strings.TrimPrefix(name, backupPrefix)
	if name == "latest" {
		keys, err := backupKeys(ctx, a.client, a.bucket, backupPrefix)
		if err != nil {
			return err
		}
		if len(keys) == 0 {
			return errors.New("the backup bucket is empty")
		}
		key = keys[len(keys)-1]
	}
	restore := a.program(ctx, "pg_restore", "--clean", "--if-exists", "--no-owner", "--single-transaction", "--dbname="+dbName())
	restore.Stdout = os.Stdout
	if err := a.read(ctx, key, restore); err != nil {
		return err
	}
	log.Printf("restored %s; start the stack again with docker compose up -d", key)
	return nil
}

func printBackupKey() error { return printSecret("MISTY_BACKUP_AGE_IDENTITY") }

func printSecret(name string) error {
	store, err := openStore(secretsDir)
	if err != nil {
		return err
	}
	value := store.Get(name)
	if value == "" {
		return fmt.Errorf("%s is missing; start the stack once first", name)
	}
	fmt.Println(value)
	return nil
}
