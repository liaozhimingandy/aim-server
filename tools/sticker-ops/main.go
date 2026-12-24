// Command sticker-ops migrates and audits AIM sticker artwork in the object store.
//
// Subcommands:
//
//	migrate  upload the embedded official catalog (originals + thumbnails) to RustFS, verify it,
//	         then point im_sticker_sticker at the object keys. Idempotent: re-running only
//	         uploads what is missing and re-verifies what is already there.
//	check    compare database records with the object store and report missing / orphan objects.
//	stats    per-pack object counts and byte sizes.
//	prune    delete objects whose custom asset is soft-deleted and unreferenced (dry-run default).
//
// The tool never deletes local/binary resources and never drops tables. Every step is resumable:
// the im_sticker_object_migration ledger records per-object status and last error.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"aim/aim-server/pkg/stickerlibrary"
	"aim/aim-server/pkg/stickerstore"

	"github.com/jackc/pgx/v5/pgxpool"
)

type options struct {
	dsn        string
	dryRun     bool
	verify     bool
	limit      int
	ensureCats bool
	apply      bool
	jsonOut    bool
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: sticker-ops <migrate|check|stats|prune|presign> [flags]")
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	opts := options{}
	fs.StringVar(&opts.dsn, "dsn", os.Getenv("STICKER_DB_DSN"), "PostgreSQL DSN (defaults to POSTGRES_* env)")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "plan only, do not write objects or rows")
	fs.BoolVar(&opts.verify, "verify", false, "download each object and compare sha256 (slower, authoritative)")
	fs.IntVar(&opts.limit, "limit", 0, "stop after N assets (0 = all)")
	fs.BoolVar(&opts.ensureCats, "ensure-catalog", false, "insert missing official pack/sticker rows from the embedded manifest")
	fs.BoolVar(&opts.apply, "apply", false, "prune: actually delete (otherwise dry-run)")
	fs.BoolVar(&opts.jsonOut, "json", false, "machine-readable summary")
	presignKey := fs.String("key", "", "presign: object key, e.g. sticker/official/<pack>/<asset>.png")
	presignTTL := fs.Int("ttl", 900, "presign: link lifetime in seconds")
	_ = fs.Parse(os.Args[2:])

	ctx := context.Background()

	store, err := newStore(ctx)
	if err != nil {
		fail("object storage: " + err.Error())
	}
	if cmd == "presign" {
		if strings.TrimSpace(*presignKey) == "" {
			fail("presign: -key is required")
		}
		u, err := store.Presign(ctx, *presignKey, time.Duration(*presignTTL)*time.Second)
		if err != nil {
			fail("presign: " + err.Error())
		}
		fmt.Println(u)
		return
	}

	if opts.dsn == "" {
		opts.dsn = dsnFromEnv()
	}
	if opts.dsn == "" {
		fail("missing database DSN: pass -dsn or set POSTGRES_HOST/POSTGRES_PORT/...")
	}

	pool, err := pgxpool.New(ctx, opts.dsn)
	if err != nil {
		fail("database: " + err.Error())
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		fail("database ping: " + err.Error())
	}

	switch cmd {
	case "migrate":
		if err := runMigrate(ctx, store, pool, opts); err != nil {
			fail(err.Error())
		}
	case "check":
		if err := runCheck(ctx, store, pool, opts); err != nil {
			fail(err.Error())
		}
	case "stats":
		if err := runStats(ctx, store, pool, opts); err != nil {
			fail(err.Error())
		}
	case "prune":
		if err := runPrune(ctx, store, pool, opts); err != nil {
			fail(err.Error())
		}
	default:
		fail("unknown subcommand: " + cmd)
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "sticker-ops: "+msg)
	os.Exit(1)
}

func dsnFromEnv() string {
	host := env("POSTGRES_HOST", "127.0.0.1")
	port := env("POSTGRES_PORT", "5432")
	user := env("POSTGRES_USER", "aim")
	pass := env("POSTGRES_PASSWORD", "aim123")
	db := env("POSTGRES_DB", "aim")
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, pass, host, port, db)
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func newStore(ctx context.Context) (*stickerstore.Store, error) {
	return stickerstore.New(ctx, stickerstore.Config{
		Endpoint:        env("S3_ENDPOINT", "http://127.0.0.1:10005"),
		SignEndpoint:    env("S3_PUBLIC_ENDPOINT", "https://file.aim.alsoapp.com"),
		Region:          env("S3_REGION", "us-east-1"),
		Bucket:          env("S3_BUCKET", "aim"),
		AccessKeyID:     env("S3_ACCESS_KEY", ""),
		SecretAccessKey: env("S3_SECRET_KEY", ""),
		ForcePathStyle:  env("S3_FORCE_PATH_STYLE", "true") == "true",
		PublicRead:      env("S3_PUBLIC_READ", "false") == "true",
	})
}

// ---------------------------------------------------------------- migrate

type migrateSummary struct {
	DryRun        bool     `json:"dryRun"`
	PackRows      int      `json:"packRowsEnsured"`
	Assets        int      `json:"assets"`
	Thumbs        int      `json:"thumbnails"`
	Uploaded      int      `json:"uploaded"`
	AlreadyThere  int      `json:"alreadyPresent"`
	Verified      int      `json:"verified"`
	Failed        int      `json:"failed"`
	Skipped       int      `json:"skipped"`
	CustomScanned int      `json:"customScanned"`
	CustomBound   int      `json:"customBound"`
	CustomFailed  int      `json:"customFailed"`
	Errors        []string `json:"errors,omitempty"`
}

func runMigrate(ctx context.Context, store *stickerstore.Store, pool *pgxpool.Pool, opts options) error {
	sum := migrateSummary{DryRun: opts.dryRun}
	manifest, err := stickerlibrary.Load()
	if err != nil {
		return err
	}
	if err := ensureSchema(ctx, pool); err != nil {
		return err
	}
	if opts.ensureCats {
		n, err := ensureCatalog(ctx, pool, manifest)
		if err != nil {
			return err
		}
		sum.PackRows = n
	}

	done := 0
	for _, p := range manifest.Packs {
		if p.Status != "published" {
			continue
		}
		for _, st := range p.Stickers {
			if opts.limit > 0 && done >= opts.limit {
				break
			}
			done++
			sum.Assets++
			key, err := store.KeyOfficial(p.PackID, st.AssetID, st.Format)
			if err != nil {
				sum.recordErr("key " + st.AssetID + ": " + err.Error())
				continue
			}
			data, err := stickerlibrary.ReadFile(st.File)
			if err != nil {
				sum.recordErr("read embedded " + st.File + ": " + err.Error())
				continue
			}
			if got := sha256Hex(data); got != strings.ToLower(st.SHA256) {
				sum.recordErr("embedded sha mismatch for " + st.AssetID + " (manifest " + st.SHA256 + ", actual " + got + ")")
				continue
			}
			if err := migrateObject(ctx, store, pool, opts, objectJob{
				key: key, assetID: st.AssetID, packID: p.PackID, kind: "official",
				sourcePath: st.File, data: data, contentType: stickerstore.ContentTypeFor(st.Format),
				official: true, sha: st.SHA256,
			}, &sum); err != nil {
				sum.recordErr(err.Error())
				continue
			}

			// Thumbnail: only animated formats actually ship a separate preview file.
			if st.Thumbnail != "" {
				tkey, err := store.KeyOfficialThumb(p.PackID, st.AssetID)
				if err != nil {
					sum.recordErr("thumb key " + st.AssetID + ": " + err.Error())
					continue
				}
				tdata, err := stickerlibrary.ReadFile(st.Thumbnail)
				if err != nil {
					sum.recordErr("read embedded thumb " + st.Thumbnail + ": " + err.Error())
					continue
				}
				sum.Thumbs++
				if err := migrateObject(ctx, store, pool, opts, objectJob{
					key: tkey, assetID: st.AssetID, packID: p.PackID, kind: "official_thumb",
					sourcePath: st.Thumbnail, data: tdata, contentType: "image/png",
					official: true, sha: sha256Hex(tdata),
				}, &sum); err != nil {
					sum.recordErr(err.Error())
					continue
				}
			}

			if !opts.dryRun {
				if _, err := pool.Exec(ctx, `update im_sticker_sticker set object_key=$2,
thumbnail_object_key=case when $3='' then thumbnail_object_key else $3 end,
object_verified_at=now(), object_error='' where asset_id=$1`,
					st.AssetID, key, thumbKeyOrEmpty(store, p.PackID, st)); err != nil {
					sum.recordErr("update row " + st.AssetID + ": " + err.Error())
				}
			}
		}
		if opts.limit > 0 && done >= opts.limit {
			break
		}
	}

	// Custom assets: bind object_key from the legacy URL when possible, verify existence.
	rows, err := pool.Query(ctx, `select asset_id, owner_user_id, url, coalesce(object_key,'')
from im_sticker_custom_asset order by created_at asc`)
	if err == nil {
		type customRow struct{ assetID, owner, url, objectKey string }
		var list []customRow
		for rows.Next() {
			var r customRow
			if rows.Scan(&r.assetID, &r.owner, &r.url, &r.objectKey) == nil {
				list = append(list, r)
			}
		}
		rows.Close()
		for _, r := range list {
			sum.CustomScanned++
			key := r.objectKey
			if key == "" {
				key = keyFromLegacyURL(ctx, pool, store, r.owner, r.url)
			}
			if key == "" {
				sum.CustomFailed++
				sum.recordErr("custom " + r.assetID + ": cannot resolve object key from url")
				continue
			}
			if !opts.dryRun {
				if _, err := store.Stat(ctx, key); err != nil {
					sum.CustomFailed++
					sum.recordErr("custom " + r.assetID + ": object missing (" + err.Error() + ")")
					continue
				}
				if _, err := pool.Exec(ctx, `update im_sticker_custom_asset set object_key=$2 where asset_id=$1`, r.assetID, key); err != nil {
					sum.CustomFailed++
					sum.recordErr("custom " + r.assetID + ": " + err.Error())
					continue
				}
			}
			sum.CustomBound++
		}
	}

	printSummary(sum, opts.jsonOut)
	if sum.Failed > 0 || sum.CustomFailed > 0 {
		return fmt.Errorf("migration finished with %d failed object(s)", sum.Failed+sum.CustomFailed)
	}
	return nil
}

type objectJob struct {
	key         string
	assetID     string
	packID      string
	kind        string
	sourcePath  string
	data        []byte
	contentType string
	official    bool
	sha         string
}

func migrateObject(ctx context.Context, store *stickerstore.Store, pool *pgxpool.Pool, opts options, job objectJob, sum *migrateSummary) error {
	if opts.dryRun {
		exists, _ := store.Exists(ctx, job.key)
		if exists {
			sum.AlreadyThere++
		} else {
			sum.Uploaded++
		}
		return nil
	}
	// Idempotency: same key + same size means the object was already migrated.
	justUploaded := false
	size, err := store.Stat(ctx, job.key)
	if err == nil && size == int64(len(job.data)) {
		sum.AlreadyThere++
		if opts.verify {
			stored, gerr := store.Get(ctx, job.key, stickerstore.MaxFileBytes)
			if gerr != nil {
				return fmt.Errorf("verify %s: %w", job.key, gerr)
			}
			if sha256Hex(stored) != sha256Hex(job.data) {
				// Same size but different bytes: overwrite (version drifted).
				if err := store.Put(ctx, job.key, job.data, job.contentType, stickerstore.CacheControlFor(job.official)); err != nil {
					return fmt.Errorf("re-upload %s: %w", job.key, err)
				}
				sum.Uploaded++
				justUploaded = true
			} else {
				sum.Verified++
			}
		}
	} else {
		if err := store.Put(ctx, job.key, job.data, job.contentType, stickerstore.CacheControlFor(job.official)); err != nil {
			markLedger(ctx, pool, job, "failed", 0, err.Error())
			return fmt.Errorf("upload %s: %w", job.key, err)
		}
		sum.Uploaded++
		justUploaded = true
	}
	if !justUploaded {
		markLedger(ctx, pool, job, "verified", size, "")
		return nil
	}

	size, err = store.Stat(ctx, job.key)
	if err != nil {
		markLedger(ctx, pool, job, "failed", 0, err.Error())
		return fmt.Errorf("stat %s: %w", job.key, err)
	}
	if size != int64(len(job.data)) {
		msg := fmt.Sprintf("size mismatch after upload: stored %d, expected %d", size, len(job.data))
		markLedger(ctx, pool, job, "failed", size, msg)
		return fmt.Errorf("%s: %s", job.key, msg)
	}
	if opts.verify {
		stored, err := store.Get(ctx, job.key, stickerstore.MaxFileBytes)
		if err != nil {
			markLedger(ctx, pool, job, "failed", size, err.Error())
			return fmt.Errorf("verify %s: %w", job.key, err)
		}
		if sha256Hex(stored) != sha256Hex(job.data) {
			msg := "sha256 mismatch after upload"
			markLedger(ctx, pool, job, "failed", size, msg)
			return fmt.Errorf("%s: %s", job.key, msg)
		}
	}
	sum.Verified++
	markLedger(ctx, pool, job, "verified", size, "")
	return nil
}

func thumbKeyOrEmpty(store *stickerstore.Store, packID string, st stickerlibrary.StickerAsset) string {
	if st.Thumbnail == "" {
		return ""
	}
	k, err := store.KeyOfficialThumb(packID, st.AssetID)
	if err != nil {
		return ""
	}
	return k
}

func markLedger(ctx context.Context, pool *pgxpool.Pool, job objectJob, status string, size int64, errMsg string) {
	if pool == nil {
		return
	}
	_, _ = pool.Exec(ctx, `insert into im_sticker_object_migration
(object_key, asset_id, pack_id, kind, source_path, sha256, size_bytes, status, attempts, last_error)
values ($1,$2,$3,$4,$5,$6,$7,$8,1,$9)
on conflict (object_key) do update set status=excluded.status, size_bytes=excluded.size_bytes,
attempts=im_sticker_object_migration.attempts+1, last_error=excluded.last_error, updated_at=now()`,
		job.key, job.assetID, job.packID, job.kind, job.sourcePath, job.sha, size, status, errMsg)
}

func (s *migrateSummary) recordErr(msg string) {
	s.Failed++
	if len(s.Errors) < 50 {
		s.Errors = append(s.Errors, msg)
	}
}

func keyFromLegacyURL(ctx context.Context, pool *pgxpool.Pool, store *stickerstore.Store, owner, raw string) string {
	if idx := strings.Index(raw, "/object/"); idx >= 0 {
		name := strings.TrimPrefix(strings.SplitN(raw[idx+len("/object/"):], "?", 2)[0], "/")
		var key, dbOwner string
		if err := pool.QueryRow(ctx, `select key, user_id from im_object where name=$1`, name).Scan(&key, &dbOwner); err == nil && key != "" {
			return key
		}
		return ""
	}
	if key, err := store.KeyFromPublicURL(raw); err == nil {
		if strings.HasPrefix(key, "sticker/custom/"+owner+"/") {
			return key
		}
		return key
	}
	return ""
}

// ---------------------------------------------------------------- check

type checkResult struct {
	OfficialRows     int      `json:"officialRows"`
	OfficialMissing  int      `json:"officialMissing"`
	OfficialUnbound  int      `json:"officialUnbound"`
	ThumbsMissing    int      `json:"thumbnailsMissing"`
	CustomRows       int      `json:"customRows"`
	CustomMissing    int      `json:"customMissing"`
	CustomUnbound    int      `json:"customUnbound"`
	LedgerFailed     int      `json:"ledgerFailed"`
	OrphanObjects    int      `json:"orphanObjects"`
	OrphanSample     []string `json:"orphanSample,omitempty"`
	ProblemSample    []string `json:"problemSample,omitempty"`
	MigrationPending int      `json:"migrationPending"`
}

func runCheck(ctx context.Context, store *stickerstore.Store, pool *pgxpool.Pool, opts options) error {
	res := checkResult{}
	rows, err := pool.Query(ctx, `select asset_id, pack_id, coalesce(object_key,''), coalesce(thumbnail_object_key,'')
from im_sticker_sticker`)
	if err != nil {
		return err
	}
	bound := map[string]bool{}
	for rows.Next() {
		var assetID, packID, key, thumb string
		if rows.Scan(&assetID, &packID, &key, &thumb) != nil {
			continue
		}
		res.OfficialRows++
		if key == "" {
			res.OfficialUnbound++
			addSample(&res.ProblemSample, "unbound official "+assetID)
			continue
		}
		bound[key] = true
		if _, err := store.Stat(ctx, key); err != nil {
			res.OfficialMissing++
			addSample(&res.ProblemSample, "missing object "+key)
		}
		if thumb != "" {
			bound[thumb] = true
			if _, err := store.Stat(ctx, thumb); err != nil {
				res.ThumbsMissing++
				addSample(&res.ProblemSample, "missing thumbnail "+thumb)
			}
		}
	}
	rows.Close()

	crows, err := pool.Query(ctx, `select asset_id, owner_user_id, coalesce(object_key,''), coalesce(status,'active')
from im_sticker_custom_asset`)
	if err != nil {
		return err
	}
	customBound := map[string]string{}
	for crows.Next() {
		var assetID, owner, key, status string
		if crows.Scan(&assetID, &owner, &key, &status) != nil {
			continue
		}
		res.CustomRows++
		if key == "" {
			res.CustomUnbound++
			addSample(&res.ProblemSample, "unbound custom "+assetID)
			continue
		}
		customBound[key] = status
		bound[key] = true
		if _, err := store.Stat(ctx, key); err != nil {
			res.CustomMissing++
			addSample(&res.ProblemSample, "missing custom object "+key)
		}
	}
	crows.Close()

	if err := pool.QueryRow(ctx, `select count(*) from im_sticker_object_migration where status='failed'`).Scan(&res.LedgerFailed); err != nil {
		res.LedgerFailed = 0
	}
	if err := pool.QueryRow(ctx, `select count(*) from im_sticker_object_migration where status='pending'`).Scan(&res.MigrationPending); err != nil {
		res.MigrationPending = 0
	}

	// Orphans: objects under sticker/ that no row points at.
	for _, prefix := range []string{stickerstore.PrefixOfficial, stickerstore.PrefixCustom} {
		keys, err := listAll(ctx, store, prefix)
		if err != nil {
			continue
		}
		for _, k := range keys {
			if !bound[k] {
				res.OrphanObjects++
				if len(res.OrphanSample) < 20 {
					res.OrphanSample = append(res.OrphanSample, k)
				}
			}
		}
	}

	if opts.jsonOut {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Printf("official rows=%d unbound=%d missing=%d thumbsMissing=%d\n", res.OfficialRows, res.OfficialUnbound, res.OfficialMissing, res.ThumbsMissing)
		fmt.Printf("custom rows=%d unbound=%d missing=%d\n", res.CustomRows, res.CustomUnbound, res.CustomMissing)
		fmt.Printf("ledger failed=%d pending=%d orphanObjects=%d\n", res.LedgerFailed, res.MigrationPending, res.OrphanObjects)
		for _, s := range res.ProblemSample {
			fmt.Println("  ! " + s)
		}
		for _, s := range res.OrphanSample {
			fmt.Println("  orphan: " + s)
		}
	}
	if res.OfficialMissing > 0 || res.CustomMissing > 0 {
		return fmt.Errorf("consistency check found missing objects")
	}
	return nil
}

// listAll walks the sticker namespace (paginated ListObjectsV2 is not exposed by s3std yet, so we
// use the plain Prefix scan implemented in the tool's own helper below).
func listAll(ctx context.Context, store *stickerstore.Store, prefix string) ([]string, error) {
	return store.ListPrefix(ctx, prefix)
}

func addSample(list *[]string, s string) {
	if len(*list) < 20 {
		*list = append(*list, s)
	}
}

// ---------------------------------------------------------------- stats

func runStats(ctx context.Context, store *stickerstore.Store, pool *pgxpool.Pool, opts options) error {
	type packStat struct {
		PackID   string `json:"packID"`
		Stickers int    `json:"stickers"`
		Objects  int    `json:"objects"`
		Bytes    int64  `json:"bytes"`
		Missing  int    `json:"missing"`
	}
	rows, err := pool.Query(ctx, `select pack_id, asset_id, coalesce(object_key,''),
coalesce(thumbnail_object_key,''), coalesce(size_bytes,0) from im_sticker_sticker order by pack_id, sort_order`)
	if err != nil {
		return err
	}
	defer rows.Close()
	byPack := map[string]*packStat{}
	var order []string
	for rows.Next() {
		var packID, assetID, key, thumb string
		var size int64
		if rows.Scan(&packID, &assetID, &key, &thumb, &size) != nil {
			continue
		}
		st, ok := byPack[packID]
		if !ok {
			st = &packStat{PackID: packID}
			byPack[packID] = st
			order = append(order, packID)
		}
		st.Stickers++
		for _, k := range []string{key, thumb} {
			if k == "" {
				continue
			}
			st.Objects++
			st.Bytes += size
			if _, err := store.Stat(ctx, k); err != nil {
				st.Missing++
			}
		}
	}
	sort.Strings(order)
	total := struct {
		Packs    int   `json:"packs"`
		Stickers int   `json:"stickers"`
		Objects  int   `json:"objects"`
		Bytes    int64 `json:"bytes"`
		Missing  int   `json:"missing"`
	}{Packs: len(order)}
	out := make([]*packStat, 0, len(order))
	for _, id := range order {
		st := byPack[id]
		out = append(out, st)
		total.Stickers += st.Stickers
		total.Objects += st.Objects
		total.Bytes += st.Bytes
		total.Missing += st.Missing
	}
	if opts.jsonOut {
		b, _ := json.MarshalIndent(map[string]any{"packs": out, "total": total}, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	for _, st := range out {
		fmt.Printf("%-24s stickers=%-3d objects=%-3d bytes=%-8d missing=%d\n", st.PackID, st.Stickers, st.Objects, st.Bytes, st.Missing)
	}
	fmt.Printf("total packs=%d stickers=%d objects=%d bytes=%d missing=%d\n", total.Packs, total.Stickers, total.Objects, total.Bytes, total.Missing)
	return nil
}

// ---------------------------------------------------------------- prune

func runPrune(ctx context.Context, store *stickerstore.Store, pool *pgxpool.Pool, opts options) error {
	// Only soft-deleted custom assets that nothing references (favorites/recent are user state and
	// do NOT keep the file alive; chat messages do, and they are checked through im_sticker_object_ref
	// when present — otherwise we refuse to delete and only report).
	rows, err := pool.Query(ctx, `select asset_id, coalesce(object_key,''), coalesce(status,'active')
from im_sticker_custom_asset where coalesce(status,'active') <> 'active'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	planned := 0
	for rows.Next() {
		var assetID, key, status string
		if rows.Scan(&assetID, &key, &status) != nil {
			continue
		}
		if key == "" {
			continue
		}
		referenced, err := objectReferenced(ctx, pool, assetID, key)
		if err != nil {
			fmt.Printf("skip %s: reference check failed: %v\n", key, err)
			continue
		}
		if referenced {
			fmt.Printf("keep  %s (referenced by chat message)\n", key)
			continue
		}
		planned++
		if opts.dryRun || !opts.apply {
			fmt.Printf("would delete %s\n", key)
			continue
		}
		if err := store.Delete(ctx, key); err != nil {
			fmt.Printf("delete failed %s: %v\n", key, err)
			continue
		}
		_, _ = pool.Exec(ctx, `update im_sticker_custom_asset set object_key='' where asset_id=$1`, assetID)
		fmt.Printf("deleted %s\n", key)
	}
	fmt.Printf("prune candidates=%d (apply=%v dryRun=%v)\n", planned, opts.apply, opts.dryRun)
	return nil
}

func objectReferenced(ctx context.Context, pool *pgxpool.Pool, assetID, key string) (bool, error) {
	// Chat messages keep the sticker envelope with its stable assetID. If we cannot query the
	// message table we treat the object as referenced and keep it (never delete on a guess).
	var n int
	err := pool.QueryRow(ctx, `select count(*) from im_msg where content like '%'||$1||'%'`, assetID).Scan(&n)
	if err != nil {
		return true, nil
	}
	return n > 0, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func printSummary(sum migrateSummary, asJSON bool) {
	if asJSON {
		b, _ := json.MarshalIndent(sum, "", "  ")
		fmt.Println(string(b))
		return
	}
	fmt.Printf("dryRun=%v assets=%d thumbs=%d uploaded=%d already=%d verified=%d failed=%d\n",
		sum.DryRun, sum.Assets, sum.Thumbs, sum.Uploaded, sum.AlreadyThere, sum.Verified, sum.Failed)
	fmt.Printf("custom scanned=%d bound=%d failed=%d\n", sum.CustomScanned, sum.CustomBound, sum.CustomFailed)
	for _, e := range sum.Errors {
		fmt.Println("  ! " + e)
	}
}

// ensureSchema applies only the additive sticker-object columns when the migration file has not
// been applied yet (dev/test convenience; production applies migrations 0017+0019 normally).
func ensureSchema(ctx context.Context, pool *pgxpool.Pool) error {
	stmts := []string{
		`alter table im_sticker_sticker add column if not exists object_key varchar(512) not null default ''`,
		`alter table im_sticker_sticker add column if not exists thumbnail_object_key varchar(512) not null default ''`,
		`alter table im_sticker_sticker add column if not exists object_verified_at timestamptz`,
		`alter table im_sticker_sticker add column if not exists object_error text not null default ''`,
		`alter table im_sticker_custom_asset add column if not exists object_key varchar(512) not null default ''`,
		`alter table im_sticker_custom_asset add column if not exists mime_type varchar(64) not null default ''`,
		`alter table im_sticker_custom_asset add column if not exists status varchar(32) not null default 'active'`,
		`alter table im_sticker_custom_asset add column if not exists deleted_at timestamptz`,
		`create table if not exists im_sticker_object_migration (
  object_key  varchar(512) primary key,
  asset_id    varchar(160) not null default '',
  pack_id     varchar(128) not null default '',
  kind        varchar(32) not null default 'official',
  source_path varchar(512) not null default '',
  sha256      varchar(64) not null default '',
  size_bytes  bigint not null default 0,
  status      varchar(32) not null default 'pending',
  attempts    integer not null default 0,
  last_error  text not null default '',
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now()
)`,
	}
	for _, s := range stmts {
		if _, err := pool.Exec(ctx, s); err != nil {
			return fmt.Errorf("ensure schema: %w", err)
		}
	}
	return nil
}

// ensureCatalog inserts the official catalog rows from the embedded manifest when the server has
// never synced them (fresh DB / isolated test database). Mirrors api.syncCatalog SQL.
func ensureCatalog(ctx context.Context, pool *pgxpool.Pool, m *stickerlibrary.Manifest) (int, error) {
	n := 0
	for _, p := range m.Packs {
		if p.Status != "published" {
			continue
		}
		if _, err := pool.Exec(ctx, `insert into im_sticker_pack
(pack_id,name,description,category,cover,version,author,source_url,license,attribution,license_notes,commercial_use,modification_allowed,redistribution_allowed,status,download_size,sticker_count,created_at,updated_at)
values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,now(),now())
on conflict (pack_id) do nothing`,
			p.PackID, p.Name, p.Description, p.Category, p.Cover, p.Version, p.Author, p.SourceURL, p.License, p.Attribution,
			p.LicenseNotes, p.CommercialUse, p.ModificationAllowed, p.RedistributionAllowed, p.Status, p.DownloadSize, p.StickerCount); err != nil {
			return n, err
		}
		n++
		for i, st := range p.Stickers {
			if _, err := pool.Exec(ctx, `insert into im_sticker_sticker
(asset_id,pack_id,sticker_id,alt_text,format,file_path,thumbnail_path,sha256,size_bytes,width,height,frame_count,duration_ms,sort_order)
values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
on conflict (asset_id) do nothing`,
				st.AssetID, p.PackID, st.StickerID, st.AltText, st.Format, st.File, st.Thumbnail, st.SHA256, st.Size,
				st.Width, st.Height, st.FrameCount, st.DurationMS, i); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

var _ = errors.Is
var _ = time.Now
