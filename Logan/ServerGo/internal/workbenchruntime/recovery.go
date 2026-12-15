package workbenchruntime

import (
	"context"
	"errors"
	"os"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"logan/servergo/internal/workbench"
)

func VerifyRecovery(ctx context.Context) (workbench.RecoveryReport, error) {
	var empty workbench.RecoveryReport
	dsn, ns := os.Getenv("WORKBENCH_MYSQL_DSN"), os.Getenv("WORKBENCH_NAMESPACE")
	if dsn == "" || ns == "" {
		return empty, errors.New("explicit MySQL DSN and namespace required")
	}
	cfg := workbench.Config{Dir: os.Getenv("WORKBENCH_DATA_DIR")}
	if err := configureBlobs(&cfg, os.Getenv); err != nil {
		return empty, err
	}
	if closer, ok := cfg.Blobs.(interface{ Close() }); ok {
		defer closer.Close()
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return empty, errors.New("database unavailable")
	}
	pool, err := db.DB()
	if err != nil {
		return empty, errors.New("database unavailable")
	}
	defer pool.Close()
	store, err := workbench.NewMySQLStore(db, ns)
	if err != nil {
		return empty, errors.New("offline namespace lease unavailable")
	}
	defer store.Close()
	return store.VerifyRecovery(ctx, cfg)
}
