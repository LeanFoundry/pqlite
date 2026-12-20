package backups

func runtimeBackupConfig() BackupConfig {
	return BackupConfig{S3: "s3://private/runtime", Endpoint: "https://s3.example", AccessKey: "test-access", SecretKey: "test-secret"}
}
