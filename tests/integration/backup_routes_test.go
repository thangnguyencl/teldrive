package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/tgdrive/teldrive/internal/api"
)

// doBackupRequest sends a raw HTTP request with the given bearer token.
func doBackupRequest(t *testing.T, s *suite, token, method, path string, body io.Reader, contentType string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, s.server.URL+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := s.httpCli.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, data
}

func TestBackupBundle_ExportPreviewImport(t *testing.T) {
	s := newSuite(t)
	ctx := context.Background()

	// source user creates a nested tree + a file with parts
	_, srcClient, _ := loginWithClient(t, s, 7801, "srcuser")
	docs, err := srcClient.FilesCreate(ctx, &api.File{Name: "docs", Type: api.FileTypeFolder, Path: api.NewOptString("/")})
	if err != nil {
		t.Fatalf("create folder: %v", err)
	}
	sub, err := srcClient.FilesCreate(ctx, &api.File{
		Name: "sub", Type: api.FileTypeFolder,
		ParentId: api.NewOptUUID(docs.ID.Value),
	})
	if err != nil {
		t.Fatalf("create subfolder: %v", err)
	}
	file, err := srcClient.FilesCreate(ctx, &api.File{
		Name:      "readme.txt",
		Type:      api.FileTypeFile,
		ParentId:  api.NewOptUUID(sub.ID.Value),
		MimeType:  api.NewOptString("text/plain"),
		ChannelId: api.NewOptInt64(900101),
		Size:      api.NewOptInt64(123),
		Parts:     []api.Part{{ID: 42}},
	})
	if err != nil {
		t.Fatalf("create file: %v", err)
	}
	_ = file

	token := s.authTokenForUser(7801, "1BvXNhK1zA5P-FAKE-SESSION-7801")

	// export
	resp, bundle := doBackupRequest(t, s, token, http.MethodPost, "/backup/export", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export status = %d body=%s", resp.StatusCode, string(bundle))
	}
	if len(bundle) == 0 {
		t.Fatalf("empty export bundle")
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("content-type = %q", ct)
	}

	// preview as a different user (admin remap target)
	_, dstClient, _ := loginWithClient(t, s, 7802, "dstuser")
	dstToken := s.authTokenForUser(7802, "1BvXNhK1zA5P-FAKE-SESSION-7802")
	_ = dstClient

	prevResp, prevBody := doBackupRequest(t, s, dstToken, http.MethodPost, "/backup/preview", bytes.NewReader(bundle), "application/gzip")
	if prevResp.StatusCode != http.StatusOK {
		t.Fatalf("preview status = %d body=%s", prevResp.StatusCode, string(prevBody))
	}
	var preview api.BackupPreview
	if err := json.Unmarshal(prevBody, &preview); err != nil {
		t.Fatalf("decode preview: %v body=%s", err, string(prevBody))
	}
	if !preview.Compatible {
		t.Fatalf("preview not compatible: %s", preview.Message.Or(""))
	}
	if preview.FolderCount != 3 || preview.FileCount != 1 {
		t.Fatalf("preview counts = %d/%d", preview.FolderCount, preview.FileCount)
	}
	if preview.TotalSize != 123 {
		t.Fatalf("preview total size = %d", preview.TotalSize)
	}
	if preview.SourceUserID.Or(0) != 7801 || preview.TargetUserID != 7802 {
		t.Fatalf("user remap preview wrong: %+v %+v", preview.SourceUserID, preview.TargetUserID)
	}
	if len(preview.ChannelIds) != 1 || preview.ChannelIds[0] != 900101 {
		t.Fatalf("preview channel ids = %v", preview.ChannelIds)
	}
	if len(preview.Warnings) == 0 {
		t.Fatalf("expected warnings about missing channel access")
	}

	// import
	impResp, impBody := doBackupRequest(t, s, dstToken, http.MethodPost, "/backup/import", bytes.NewReader(bundle), "application/gzip")
	if impResp.StatusCode != http.StatusOK {
		t.Fatalf("import status = %d body=%s", impResp.StatusCode, string(impBody))
	}
	var report api.BackupImportReport
	if err := json.Unmarshal(impBody, &report); err != nil {
		t.Fatalf("decode report: %v body=%s", err, string(impBody))
	}
	if report.FolderCount != 3 || report.FileCount != 1 {
		t.Fatalf("report counts = %d/%d", report.FolderCount, report.FileCount)
	}
	if report.RemappedUserID != 7802 {
		t.Fatalf("remapped user id = %d", report.RemappedUserID)
	}
	if len(report.ChannelIds) != 1 || report.ChannelIds[0] != 900101 {
		t.Fatalf("report channel ids = %v", report.ChannelIds)
	}
	if len(report.MissingChannels) != 1 || report.MissingChannels[0] != 900101 {
		t.Fatalf("expected missing channel 900101, got %v", report.MissingChannels)
	}

	// verify the restored tree exists for the destination user
	restored, err := s.repos.Files.ListAllActiveByUser(ctx, 7802)
	if err != nil {
		t.Fatalf("list restored files: %v", err)
	}
	var haveFolder, haveSub, haveFile bool
	for _, f := range restored {
		switch f.Name {
		case "docs":
			haveFolder = true
		case "sub":
			haveSub = true
		case "readme.txt":
			haveFile = true
		}
	}
	if !haveFolder || !haveSub || !haveFile {
		t.Fatalf("restored tree incomplete: %+v", restored)
	}

	// second import must be idempotent (no duplicates)
	impResp2, impBody2 := doBackupRequest(t, s, dstToken, http.MethodPost, "/backup/import", bytes.NewReader(bundle), "application/gzip")
	if impResp2.StatusCode != http.StatusOK {
		t.Fatalf("second import status = %d body=%s", impResp2.StatusCode, string(impBody2))
	}
	restored2, err := s.repos.Files.ListAllActiveByUser(ctx, 7802)
	if err != nil {
		t.Fatalf("list restored files after re-import: %v", err)
	}
	if len(restored2) != len(restored) {
		t.Fatalf("re-import duplicated entries: before=%d after=%d", len(restored), len(restored2))
	}
}

func TestBackupBundle_InvalidAndUnauthorized(t *testing.T) {
	s := newSuite(t)

	// unauthenticated export -> 401
	resp, _ := doBackupRequest(t, s, "", http.MethodPost, "/backup/export", nil, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}

	_, _, _ = loginWithClient(t, s, 7810, "user7810")
	token := s.authTokenForUser(7810, "1BvXNhK1zA5P-FAKE-SESSION-7810")

	// invalid bundle -> 400
	resp, body := doBackupRequest(t, s, token, http.MethodPost, "/backup/preview", bytes.NewReader([]byte("not-a-tar")), "application/gzip")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad preview, got %d body=%s", resp.StatusCode, string(body))
	}
	resp, body = doBackupRequest(t, s, token, http.MethodPost, "/backup/import", bytes.NewReader([]byte("not-a-tar")), "application/gzip")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad import, got %d body=%s", resp.StatusCode, string(body))
	}
}
