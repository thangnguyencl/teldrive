package services

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tgdrive/teldrive/internal/api"
	jetmodel "github.com/tgdrive/teldrive/internal/database/jet/gen/model"
	"github.com/tgdrive/teldrive/internal/database/types"
	"github.com/tgdrive/teldrive/internal/utils"
)

func makeTestBundle(t *testing.T, manifest BundleManifest, metadata BundleMetadata) []byte {
	t.Helper()
	buf := &bytes.Buffer{}
	gz := gzip.NewWriter(buf)
	tw := tar.NewWriter(gz)
	add := func(name string, data []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Now()}); err != nil {
			t.Fatalf("write header %s: %v", name, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	mb, _ := json.Marshal(manifest)
	md, _ := json.Marshal(metadata)
	add(bundleManifestName, mb)
	add(bundleMetadataName, md)
	add(bundleConfigNote, []byte("note"))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBuildBundleEntriesAndTree(t *testing.T) {
	rootID := uuid.New()
	folderID := uuid.New()
	fileID := uuid.New()
	chID := int64(555)
	size := int64(1024)
	files := []jetmodel.Files{
		{ID: rootID, Name: "root", Type: "folder", MimeType: "drive/folder", UserID: 1, Status: utils.Ptr("active")},
		{ID: folderID, Name: "docs", Type: "folder", MimeType: "drive/folder", UserID: 1, Status: utils.Ptr("active"), ParentID: &rootID},
		{
			ID: fileID, Name: "a.pdf", Type: "file", MimeType: "application/pdf", UserID: 1, Status: utils.Ptr("active"),
			ParentID: &folderID, Size: &size, ChannelID: &chID,
			Parts: &types.JSONB[types.Parts]{Data: types.Parts{{ID: 101, Salt: "s1"}, {ID: 102}}},
		},
	}
	entries, channelIDs, folderCount, fileCount, totalSize := buildBundleEntries(files)
	if folderCount != 2 || fileCount != 1 || totalSize != 1024 {
		t.Fatalf("counts = %d/%d/%d", folderCount, fileCount, totalSize)
	}
	if len(channelIDs) != 1 || channelIDs[0] != 555 {
		t.Fatalf("channelIDs = %v", channelIDs)
	}
	if len(entries) != 3 || len(entries[2].Parts) != 2 || entries[2].Parts[0].MessageID != 101 || entries[2].Parts[1].MessageID != 102 {
		t.Fatalf("entries = %+v", entries)
	}
	if entries[2].ChannelID == nil || *entries[2].ChannelID != 555 {
		t.Fatalf("channel id missing")
	}

	tree := buildTree(entries)
	want := []string{"root/", "root/docs/", "root/docs/a.pdf"}
	if len(tree) != len(want) {
		t.Fatalf("tree = %v, want %v", tree, want)
	}
	for i := range want {
		if tree[i] != want[i] {
			t.Fatalf("tree[%d] = %q, want %q", i, tree[i], want[i])
		}
	}
}

func TestOrderEntriesParentsBeforeChildren(t *testing.T) {
	files := []BundleFileEntry{
		{ID: "c", ParentID: utils.Ptr("b"), Name: "c.txt", Type: "file"},
		{ID: "b", ParentID: utils.Ptr("a"), Name: "child", Type: "folder"},
		{ID: "a", ParentID: utils.Ptr("root"), Name: "parent", Type: "folder"},
		{ID: "root", Name: "root", Type: "folder"},
		{ID: "z", Name: "z.txt", Type: "file"},
	}
	ordered, err := orderEntries(files)
	if err != nil {
		t.Fatalf("orderEntries: %v", err)
	}
	pos := map[string]int{}
	for i, e := range ordered {
		pos[e.ID] = i
	}
	if pos["root"] > pos["a"] || pos["a"] > pos["b"] || pos["b"] > pos["c"] {
		t.Fatalf("unexpected order: %v", ordered)
	}
	if pos["c"] < pos["b"] || pos["z"] < pos["root"] {
		t.Fatalf("files must come after folders: %v", ordered)
	}
}

func TestOrderEntriesDetectsCycle(t *testing.T) {
	files := []BundleFileEntry{
		{ID: "a", ParentID: utils.Ptr("b"), Name: "a", Type: "folder"},
		{ID: "b", ParentID: utils.Ptr("a"), Name: "b", Type: "folder"},
	}
	if _, err := orderEntries(files); err == nil {
		t.Fatalf("expected cycle error")
	}
}

func TestParseBundleRoundTrip(t *testing.T) {
	manifest := BundleManifest{SchemaVersion: BundleFormatVersion, ExportedAt: time.Now().UTC(), ChannelIDs: []int64{7}, IncludesSecrets: false}
	metadata := BundleMetadata{SchemaVersion: 1, Files: []BundleFileEntry{{ID: "x", Name: "x", Type: "file"}}}
	data := makeTestBundle(t, manifest, metadata)
	m, md, err := parseBundle(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("parseBundle: %v", err)
	}
	if m.SchemaVersion != BundleFormatVersion || len(md.Files) != 1 || md.Files[0].Name != "x" {
		t.Fatalf("parsed = %+v / %+v", m, md)
	}

	if _, _, err := parseBundle(bytes.NewReader([]byte("not a tar"))); err == nil {
		t.Fatalf("expected error for invalid bundle")
	}
	if _, _, err := parseBundle(bytes.NewReader(nil)); err == nil {
		t.Fatalf("expected error for empty bundle")
	}
	// missing manifest
	buf := &bytes.Buffer{}
	gz := gzip.NewWriter(buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "other.txt", Mode: 0o644, Size: 1})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	_ = gz.Close()
	if _, _, err := parseBundle(bytes.NewReader(buf.Bytes())); err == nil {
		t.Fatalf("expected error for missing manifest")
	}
}

func TestValidateManifest(t *testing.T) {
	if err := validateManifest(&BundleManifest{SchemaVersion: 1}); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	if err := validateManifest(&BundleManifest{SchemaVersion: 999}); err == nil {
		t.Fatalf("newer schema version should be rejected")
	}
	if err := validateManifest(&BundleManifest{}); err == nil {
		t.Fatalf("missing schema version should be rejected")
	}
}

func TestParseBundleFullWithDBDump(t *testing.T) {
	manifest := BundleManifest{SchemaVersion: BundleFormatVersion, ExportedAt: time.Now().UTC(), ChannelIDs: []int64{7}}
	metadata := BundleMetadata{SchemaVersion: 1, Files: []BundleFileEntry{{ID: "x", Name: "x", Type: "file"}}}
	base := makeTestBundle(t, manifest, metadata)
	// rebuild with a postgres.dump member appended
	buf := &bytes.Buffer{}
	gz := gzip.NewWriter(buf)
	tw := tar.NewWriter(gz)
	add := func(name string, data []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Now()}); err != nil {
			t.Fatalf("header: %v", err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	mb, _ := json.Marshal(manifest)
	md, _ := json.Marshal(metadata)
	add(bundleManifestName, mb)
	add(bundleMetadataName, md)
	add(bundleDBDumpName, []byte("-- pg dump\nSELECT 1;\n"))
	_ = tw.Close()
	_ = gz.Close()

	// parseBundle (old API) still works
	if _, _, err := parseBundle(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("parseBundle with dump member: %v", err)
	}
	// parseBundleFull exposes the dump and flags metadata.HasDBDump
	p, err := parseBundleFull(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("parseBundleFull: %v", err)
	}
	if len(p.DBDump) == 0 || !p.Metadata.HasDBDump {
		t.Fatalf("expected db dump bytes and HasDBDump, got len=%d has=%v", len(p.DBDump), p.Metadata.HasDBDump)
	}
	// bundle without dump has no DBDump
	p2, err := parseBundleFull(bytes.NewReader(base))
	if err != nil {
		t.Fatalf("parseBundleFull base: %v", err)
	}
	if len(p2.DBDump) != 0 || p2.Metadata.HasDBDump {
		t.Fatalf("expected no db dump for base bundle")
	}
}

func TestBackupChannelNamingAndCaption(t *testing.T) {
	ts := time.Date(2027, 1, 2, 14, 5, 6, 0, time.UTC)
	metaName := buildBackupFileName(ts, false)
	if metaName != "teldrive-backup_20270102-140506_meta.tar.gz" {
		t.Fatalf("unexpected meta filename %q", metaName)
	}
	pgName := buildBackupFileName(ts, true)
	if pgName != "teldrive-backup_20270102-140506_pgdump.tar.gz" {
		t.Fatalf("unexpected pgdump filename %q", pgName)
	}
	if !backupFileNamePattern.MatchString(metaName) || !backupFileNamePattern.MatchString(pgName) {
		t.Fatalf("generated names must match pattern")
	}
	if backupFileNamePattern.MatchString("teldrive-backup_20270102-140506.tar.gz") {
		t.Fatalf("old name without kind must not match")
	}
	if !isBackupFileName(metaName) || !isBackupFileName("dir/"+pgName) || isBackupFileName("other.tar.gz") {
		t.Fatalf("isBackupFileName mismatch")
	}

	payload := []byte("hello backup")
	sha := backupBundleSHA256(payload)
	caption := buildBackupCaption(true, ts, int64(len(payload)), sha, "note")
	if !strings.Contains(caption, "has_postgres_dump: true") || !strings.Contains(caption, "sha256: "+sha) ||
		!strings.Contains(caption, "size_bytes: 12") || !strings.Contains(caption, "created: 2027-01-02T14:05:06Z") {
		t.Fatalf("unexpected caption: %s", caption)
	}
	if got := extractCaptionSHA256(caption); got != sha {
		t.Fatalf("extract sha: got %q want %q", got, sha)
	}
	if got := extractCaptionSHA256("no checksum here"); got != "" {
		t.Fatalf("expected empty sha, got %q", got)
	}
}

func TestBackupBundleCache(t *testing.T) {
	c := newBackupBundleCache()
	data := []byte("bundle")
	c.put(10, 5, data, "sha1")
	got, sha, ok := c.get(10, 5)
	if !ok || string(got) != "bundle" || sha != "sha1" {
		t.Fatalf("cache get mismatch ok=%v sha=%s", ok, sha)
	}
	if _, _, ok := c.get(10, 6); ok {
		t.Fatalf("unexpected hit for other message")
	}
	// bounded to 3 entries
	c.put(10, 6, data, "sha2")
	c.put(10, 7, data, "sha3")
	c.put(10, 8, data, "sha4")
	if _, _, ok := c.get(10, 5); ok {
		t.Fatalf("oldest entry should be evicted")
	}
}

func TestNormalizeBackupChannelID(t *testing.T) {
	cases := []struct {
		in   int64
		want int64
		fail bool
	}{
		{3993163254, 3993163254, false},
		{-1003993163254, 3993163254, false},
		{1003993163254, 3993163254, false},
		{-3993163254, 3993163254, false},
		{0, 0, true},
	}
	for _, c := range cases {
		got, err := normalizeBackupChannelID(c.in)
		if c.fail {
			if err == nil {
				t.Fatalf("normalize(%d): expected error", c.in)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("normalize(%d) = %d, %v; want %d", c.in, got, err, c.want)
		}
	}
	for _, raw := range []string{"3993163254", "-1003993163254", " 3993163254 "} {
		got, err := parseBackupChannelID(raw)
		if err != nil || got != 3993163254 {
			t.Fatalf("parse(%q)=%d,%v", raw, got, err)
		}
	}
	if _, err := parseBackupChannelID("abc"); err == nil {
		t.Fatalf("expected error for invalid id")
	}
}

func TestBackupJobRegistry(t *testing.T) {
	r := newBackupJobRegistry()
	job := newBackupJob(7, "send", 123)
	r.add(job)
	got, ok := r.get(job.id)
	if !ok || got.userID != 7 {
		t.Fatalf("job not found")
	}
	job.setStage("packaging", 5, "packing")
	snap := job.snapshot()
	if snap.Status != "running" || snap.Stage != "packaging" || snap.Progress.Value != 5 {
		t.Fatalf("unexpected snapshot %+v", snap)
	}
	job.finish(&api.BackupChannelSendResult{ChannelID: 123, MessageID: 9, FileName: "x", SHA256: "a"}, nil)
	snap = job.snapshot()
	if snap.Status != "done" || snap.Stage != "done" || snap.Send.Value.MessageID != 9 {
		t.Fatalf("unexpected finished snapshot %+v", snap)
	}

	job2 := newBackupJob(7, "restore", 123)
	r.add(job2)
	job2.fail(502, errors.New("boom"))
	snap = job2.snapshot()
	if snap.Status != "failed" || snap.ErrorCode.Value != 502 || snap.Message.Value != "boom" {
		t.Fatalf("unexpected failed snapshot %+v", snap)
	}
}
