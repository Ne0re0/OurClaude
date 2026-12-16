package database

// schemaModels is kept in dependency order. The same list drives schema
// creation and full-database migrations, which prevents new tables from being
// silently omitted from a SQLite-to-server migration.
func schemaModels() []any {
	return []any{
		&Admin{},
		&Team{},
		&Pool{},
		&ClaudeAccount{},
		&User{},
		&UsageLog{},
		&WebhookConfig{},
		&AuditLog{},
		&InviteToken{},
		&DownloadLink{},
		&AdminSession{},
		&ModelAlias{},
		&UserBinaryDownload{},
		&ConversationLog{},
		&AccountPool{},
		&UserPool{},
		&UserTeam{},
		&TeamAccount{},
		&InvitePool{},
		&SetupToken{},
		&MCPServer{},
		&AccountQuota{},
		&Setting{},
	}
}
