package services

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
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
