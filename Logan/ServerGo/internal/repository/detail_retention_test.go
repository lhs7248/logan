package repository

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestPruneDetailsPreservesSourceAndLeavesReparseLazy(t *testing.T) {
	r, m := maintenanceMock(t)
	m.ExpectQuery("SELECT id FROM logan_task WHERE status=1.*update_time.*LIMIT").WithArgs(int64(100), int64(200), 10).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(7))
	m.ExpectBegin()
	expectMaintenanceLock(m, true)
	m.ExpectExec("INSERT INTO logan_processing_job.*ON DUPLICATE KEY UPDATE task_id=task_id").WithArgs("native", int64(7)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT .* AS active FROM logan_processing_job.*FOR UPDATE").WithArgs("native", int64(7)).WillReturnRows(sqlmock.NewRows([]string{"active"}).AddRow(0))
	m.ExpectQuery("SELECT id FROM logan_task WHERE id=.*status=1.*FOR UPDATE").WithArgs(int64(7), int64(100), int64(200)).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(7))
	m.ExpectQuery("SELECT id FROM logan_log_detail WHERE task_id=.*LIMIT 500").WithArgs(int64(7), int64(0)).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(21))
	m.ExpectExec("DELETE d FROM logan_log_detail AS d FORCE INDEX").WithArgs(int64(21), int64(7)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("UPDATE logan_task SET status=0 WHERE id=").WithArgs(int64(7)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("DELETE FROM logan_processing_job WHERE kind=.*task_id=").WithArgs("native", int64(7)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectCommit()
	m.ExpectQuery("SELECT id FROM web_task WHERE status=1.*update_time.*LIMIT").WithArgs(int64(100), int64(200), 10).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if n, err := r.PruneDetails(context.Background(), maintenanceLease(), 100, 200, 10, "scope"); err != nil || n != 1 {
		t.Fatalf("prune details = %d, %v", n, err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPruneDetailsSkipsActiveProcessing(t *testing.T) {
	r, m := maintenanceMock(t)
	m.ExpectQuery("SELECT id FROM logan_task WHERE status=1.*LIMIT").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(7))
	m.ExpectBegin()
	expectMaintenanceLock(m, true)
	m.ExpectExec("INSERT INTO logan_processing_job").WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectQuery("SELECT .* AS active FROM logan_processing_job.*FOR UPDATE").WillReturnRows(sqlmock.NewRows([]string{"active"}).AddRow(1))
	m.ExpectCommit()
	m.ExpectQuery("SELECT id FROM web_task WHERE status=1.*LIMIT").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if n, err := r.PruneDetails(context.Background(), maintenanceLease(), 100, 200, 10, "scope"); err != nil || n != 0 {
		t.Fatalf("active processing was not skipped: %d, %v", n, err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPruneDetailsRechecksFreshPublicationUnderLock(t *testing.T) {
	r, m := maintenanceMock(t)
	m.ExpectQuery("SELECT id FROM logan_task WHERE status=1.*LIMIT").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(7))
	m.ExpectBegin()
	expectMaintenanceLock(m, true)
	m.ExpectExec("INSERT INTO logan_processing_job").WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectQuery("SELECT .* AS active FROM logan_processing_job.*FOR UPDATE").WillReturnRows(sqlmock.NewRows([]string{"active"}).AddRow(0))
	// Between the scan and the lock, status/update_time can change. An empty
	// locking read rolls back the placeholder and never touches the details.
	m.ExpectQuery("SELECT id FROM logan_task WHERE id=.*status=1.*FOR UPDATE").WithArgs(int64(7), int64(100), int64(200)).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	m.ExpectRollback()
	m.ExpectQuery("SELECT id FROM web_task WHERE status=1.*LIMIT").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if n, err := r.PruneDetails(context.Background(), maintenanceLease(), 100, 200, 10, "scope"); err != nil || n != 0 {
		t.Fatalf("fresh publication was not preserved: %d, %v", n, err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
