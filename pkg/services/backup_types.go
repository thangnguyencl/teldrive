package services

import "time"

// BundleFormatVersion is the schema version of the backup bundle manifest.
const BundleFormatVersion = 1

// BundleManifest is stored under manifest.json inside the .tar.gz bundle.
type BundleManifest struct {
	SchemaVersion int       `json:"schema_version"`
	ExportedAt    time.Time `json:"exported_at"`
	ChannelIDs    []int64   `json:"channel_ids"`
	// AppVersion is informational and not required for compatibility checks.
	AppVersion string `json:"app_version,omitempty"`
	// IncludesSecrets reports whether the config note contains sensitive values.
	IncludesSecrets bool `json:"includes_secrets"`
}

// BundleFileEntry is a single file or folder in metadata.json.
type BundleFileEntry struct {
	ID        string       `json:"id"`
	ParentID  *string      `json:"parent_id,omitempty"`
	Name      string       `json:"name"`
	Type      string       `json:"type"`
	MimeType  string       `json:"mime_type"`
	Category  *string      `json:"category,omitempty"`
	Size      *int64       `json:"size,omitempty"`
	Encrypted bool         `json:"encrypted"`
	Hash      *string      `json:"hash,omitempty"`
	Parts     []BundlePart `json:"parts,omitempty"`
	ChannelID *int64       `json:"channel_id,omitempty"`
	CreatedAt *time.Time   `json:"created_at,omitempty"`
	UpdatedAt *time.Time   `json:"updated_at,omitempty"`
	Children  []string     `json:"children,omitempty"`
}

// BundlePart maps a file part to its Telegram message id and optional salt.
type BundlePart struct {
	MessageID int    `json:"message_id"`
	Salt      string `json:"salt,omitempty"`
}

// BundleMetadata is stored under metadata.json inside the bundle.
type BundleMetadata struct {
	SchemaVersion int               `json:"schema_version"`
	ExportedAt    time.Time         `json:"exported_at"`
	Tree          []string          `json:"tree"`
	Files         []BundleFileEntry `json:"files"`
	Channels      []BundleChannel   `json:"channels,omitempty"`
	// UserID is the identifier the data was exported from; it is informational
	// only and never used to authorize the import (the current admin is used).
	UserID      int64  `json:"user_id,omitempty"`
	UserName    string `json:"user_name,omitempty"`
	FolderCount int    `json:"folder_count"`
	FileCount   int    `json:"file_count"`
	TotalSize   int64  `json:"total_size"`
	// HasDBDump reports that the archive also contains a postgres.dump member.
	HasDBDump bool `json:"has_db_dump,omitempty"`
}

// BundleChannel is channel information collected during export.
type BundleChannel struct {
	ChannelID   int64  `json:"channel_id"`
	ChannelName string `json:"channel_name,omitempty"`
}

// BackupImportReport is returned after a successful restore.
type BackupImportReport struct {
	FolderCount     int      `json:"folder_count"`
	FileCount       int      `json:"file_count"`
	TotalSize       int64    `json:"total_size"`
	ChannelIDs      []int64  `json:"channel_ids"`
	RemappedUserID  int64    `json:"remapped_user_id"`
	SourceUserID    int64    `json:"source_user_id,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
	MissingChannels []int64  `json:"missing_channels,omitempty"`
	// DBRestored reports whether a postgres.dump member was restored.
	DBRestored bool   `json:"db_restored,omitempty"`
	DBMessage  string `json:"db_message,omitempty"`
}

// BackupPreview describes what a restore would do before the user confirms.
type BackupPreview struct {
	Manifest           BundleManifest  `json:"manifest"`
	HasDBDump          bool            `json:"has_db_dump"`
	DBDumpSizeBytes    int64           `json:"db_dump_size_bytes,omitempty"`
	Compatible         bool            `json:"compatible"`
	Message            string          `json:"message,omitempty"`
	FolderCount        int             `json:"folder_count"`
	FileCount          int             `json:"file_count"`
	TotalSize          int64           `json:"total_size"`
	SourceUserID       int64           `json:"source_user_id,omitempty"`
	SourceUserName     string          `json:"source_user_name,omitempty"`
	TargetUserID       int64           `json:"target_user_id"`
	ChannelIDs         []int64         `json:"channel_ids"`
	ChannelAccess      []ChannelAccess `json:"channel_access,omitempty"`
	HasTelegramSession bool            `json:"has_telegram_session"`
	Warnings           []string        `json:"warnings,omitempty"`
}

// ChannelAccess reports whether the current user can access a channel.
type ChannelAccess struct {
	ChannelID   int64  `json:"channel_id"`
	ChannelName string `json:"channel_name,omitempty"`
	Accessible  bool   `json:"accessible"`
	Error       string `json:"error,omitempty"`
}
