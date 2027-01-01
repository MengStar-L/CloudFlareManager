package r2

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/accounts"
)

type OperationClass string

const (
	OperationClassA OperationClass = "class_a"
	OperationClassB OperationClass = "class_b"
)

type AccountUsage struct {
	AccountID       string    `json:"account_id"`
	Month           string    `json:"usage_month"`
	ManagedBytes    int64     `json:"managed_bytes"`
	UnmanagedBytes  int64     `json:"unmanaged_bytes"`
	ReservedBytes   int64     `json:"reserved_bytes"`
	StorageLimit    int64     `json:"account_storage_soft_limit_bytes"`
	ClassAOps       int64     `json:"class_a_ops"`
	ClassALimit     int64     `json:"class_a_soft_limit"`
	ClassBOps       int64     `json:"class_b_ops"`
	ClassBLimit     int64     `json:"class_b_soft_limit"`
	UsageIncomplete bool      `json:"usage_incomplete"`
	UsageCheckedAt  time.Time `json:"usage_checked_at"`
}

func usageMonth(value time.Time) string {
	return value.UTC().Format("2006-01")
}

func (s *Store) ConsumeOperation(ctx context.Context, accountID string, class OperationClass) error {
	return s.recordOperation(ctx, accountID, class, true)
}

func (s *Store) RecordOperation(ctx context.Context, accountID string, class OperationClass) error {
	return s.recordOperation(ctx, accountID, class, false)
}

func (s *Store) recordOperation(ctx context.Context, accountID string, class OperationClass, enforce bool) error {
	if accountID == "" {
		return errors.New("account id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.recordOperationTx(ctx, tx, accountID, class, enforce); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) recordOperationTx(ctx context.Context, tx *sql.Tx, accountID string, class OperationClass, enforce bool) error {
	month := usageMonth(time.Now())
	var classA, classB int64
	err := tx.QueryRowContext(ctx, `SELECT class_a_ops, class_b_ops FROM r2_account_usage_monthly
		WHERE account_id = ? AND usage_month = ?`, accountID, month).Scan(&classA, &classB)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	switch class {
	case OperationClassA:
		if enforce && classA+1 > s.limits.ClassA {
			return ErrQuotaExceeded
		}
		classA++
	case OperationClassB:
		if enforce && classB+1 > s.limits.ClassB {
			return ErrQuotaExceeded
		}
		classB++
	default:
		return fmt.Errorf("unknown operation class %q", class)
	}
	now := time.Now().Unix()
	_, err = tx.ExecContext(ctx, `INSERT INTO r2_account_usage_monthly(
		account_id, usage_month, class_a_ops, class_b_ops, updated_at) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(account_id, usage_month) DO UPDATE SET class_a_ops = excluded.class_a_ops,
		class_b_ops = excluded.class_b_ops, updated_at = excluded.updated_at`, accountID, month, classA, classB, now)
	return err
}

func (s *Store) GetAccountUsage(ctx context.Context, accountID string) (AccountUsage, error) {
	usage := AccountUsage{
		AccountID: accountID, Month: usageMonth(time.Now()), UsageIncomplete: true, StorageLimit: s.limits.AccountStorageBytes,
		ClassALimit: s.limits.ClassA, ClassBLimit: s.limits.ClassB,
	}
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(storage_bytes), 0),
		COALESCE(SUM(reserved_storage_bytes), 0) FROM r2_physical_buckets WHERE account_id = ?`,
		accountID).Scan(&usage.ManagedBytes, &usage.ReservedBytes)
	if err != nil {
		return AccountUsage{}, err
	}
	var checked int64
	err = s.db.QueryRowContext(ctx, `SELECT unmanaged_storage_bytes, usage_checked_at, usage_incomplete
		FROM r2_account_capacity WHERE account_id = ?`, accountID).Scan(&usage.UnmanagedBytes, &checked, &usage.UsageIncomplete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return AccountUsage{}, err
	}
	if checked > 0 {
		usage.UsageCheckedAt = time.Unix(checked, 0)
	}
	err = s.db.QueryRowContext(ctx, `SELECT class_a_ops, class_b_ops FROM r2_account_usage_monthly
		WHERE account_id = ? AND usage_month = ?`, accountID, usage.Month).Scan(&usage.ClassAOps, &usage.ClassBOps)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return AccountUsage{}, err
	}
	return usage, nil
}

func (s *Store) SetUnmanagedStorage(ctx context.Context, accountID string, bytes int64, checkedAt time.Time) error {
	if accountID == "" || bytes < 0 {
		return errors.New("account id and non-negative storage are required")
	}
	if checkedAt.IsZero() {
		checkedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO r2_account_capacity(
		account_id, unmanaged_storage_bytes, usage_checked_at, updated_at,usage_incomplete) VALUES(?, ?, ?, ?,0)
		ON CONFLICT(account_id) DO UPDATE SET unmanaged_storage_bytes = excluded.unmanaged_storage_bytes,
		usage_checked_at = excluded.usage_checked_at, updated_at = excluded.updated_at,usage_incomplete=0`,
		accountID, bytes, checkedAt.Unix(), time.Now().Unix())
	return err
}

func (s *Store) ApplyAccountCapacity(ctx context.Context, accountID string, observed map[string]int64, unmanaged int64, checkedAt time.Time) error {
	return s.applyCapacitySamples(ctx, accountID, observed, unmanaged, checkedAt, nil, true)
}

func (s *Store) applyCapacitySamples(ctx context.Context, accountID string, observed map[string]int64, unmanaged int64, checkedAt time.Time, timestamps map[string]time.Time, complete bool) error {
	if accountID == "" || unmanaged < 0 {
		return errors.New("account id and non-negative unmanaged storage are required")
	}
	if checkedAt.IsZero() {
		checkedAt = time.Now()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for bucketID, remoteBytes := range observed {
		if remoteBytes < 0 {
			return errors.New("observed bucket storage cannot be negative")
		}
		var indexedBytes, cleanupBytes int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0) FROM r2_objects
			WHERE physical_bucket_id = ? AND state = ?`, bucketID, StateCommitted).Scan(&indexedBytes); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0) FROM r2_physical_cleanups
			WHERE physical_bucket_id = ?`, bucketID).Scan(&cleanupBytes); err != nil {
			return err
		}
		minimum := indexedBytes + cleanupBytes
		if remoteBytes < minimum {
			remoteBytes = minimum
		}
		sample := timestamps[bucketID]
		if sample.IsZero() {
			sample = checkedAt
		}
		result, err := tx.ExecContext(ctx, `UPDATE r2_physical_buckets SET storage_bytes = ?, usage_checked_at = ?,
			updated_at = ? WHERE id = ? AND account_id = ?`, remoteBytes, sample.Unix(), time.Now().Unix(), bucketID, accountID)
		if err != nil {
			return err
		}
		if affected, _ := result.RowsAffected(); affected != 1 {
			return ErrBucketNotFound
		}
	}
	if !complete {
		// A partial inventory cannot lower the last reliable estimate.
		_, err = tx.ExecContext(ctx, `INSERT INTO r2_account_capacity(account_id,unmanaged_storage_bytes,usage_checked_at,updated_at,usage_incomplete)
 VALUES(?,?,0,?,1) ON CONFLICT(account_id) DO UPDATE SET usage_incomplete=1,
 unmanaged_storage_bytes=MAX(unmanaged_storage_bytes,excluded.unmanaged_storage_bytes), updated_at=excluded.updated_at`, accountID, unmanaged, time.Now().Unix())
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO r2_account_capacity(
		account_id, unmanaged_storage_bytes, usage_checked_at, updated_at,usage_incomplete) VALUES(?, ?, ?, ?,0)
		ON CONFLICT(account_id) DO UPDATE SET unmanaged_storage_bytes = excluded.unmanaged_storage_bytes,
		usage_checked_at = excluded.usage_checked_at, updated_at = excluded.updated_at,usage_incomplete=0`,
		accountID, unmanaged, checkedAt.Unix(), time.Now().Unix())
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s Service) SyncAccountCapacity(ctx context.Context) error {
	if s.Index == nil || s.Accounts == nil {
		return errors.New("R2 service is not configured")
	}
	provider := s.Usage
	if provider == nil {
		provider = accounts.RemoteClient{}
	}
	accountList, err := s.Accounts.List(ctx)
	if err != nil {
		return err
	}
	buckets, err := s.Index.ListBuckets(ctx)
	if err != nil {
		return err
	}
	var firstErr error
	for _, publicAccount := range accountList {
		if !publicAccount.Enabled {
			continue
		}
		account, err := s.Accounts.Get(ctx, publicAccount.ID, true)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		usage, err := provider.R2BucketUsage(ctx, account.CloudflareAccountID, account.APIToken)
		var counts map[string]int
		defaults := make(map[string]bool)
		complete := len(usage) > 0
		if inventory, ok := provider.(interface {
			R2BucketsAllJurisdictions(context.Context, string, string) (accounts.RemoteBucketList, error)
		}); ok && err == nil {
			var list accounts.RemoteBucketList
			list, err = inventory.R2BucketsAllJurisdictions(ctx, account.CloudflareAccountID, account.APIToken)
			counts = list.NameCounts()
			complete = complete && len(list.Warnings) == 0 && len(counts) == len(usage)
			for _, item := range list.Buckets {
				if item.Jurisdiction == "default" || item.Jurisdiction == "" {
					defaults[item.Name] = true
				}
				if _, exists := usage[item.Name]; !exists || counts[item.Name] != 1 {
					complete = false
				}
			}
		}
		if err != nil {
			if markErr := s.Index.applyCapacitySamples(ctx, account.ID, nil, 0, time.Now(), nil, false); markErr != nil {
				err = errors.Join(err, markErr)
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		managedNames := make(map[string]PhysicalBucket)
		var locked []string
		for _, bucket := range buckets {
			if bucket.AccountID != account.ID {
				continue
			}
			managedNames[bucket.Name] = bucket
			if err := s.Index.AcquireBucketMaintenance(ctx, bucket.ID, "account-capacity-sync"); err != nil {
				for _, id := range locked {
					_ = s.Index.ReleaseBucketMaintenance(context.Background(), id)
				}
				if firstErr == nil {
					firstErr = err
				}
				locked = nil
				break
			}
			locked = append(locked, bucket.ID)
		}
		if locked == nil && len(managedNames) != 0 {
			continue
		}
		observed := make(map[string]int64, len(managedNames))
		timestamps := make(map[string]time.Time)
		var unmanaged int64
		for name, item := range usage {
			if counts != nil && counts[name] != 1 {
				complete = false
				continue
			}
			bytes := item.PayloadBytes + item.MetadataBytes
			if bucket, ok := managedNames[name]; ok {
				if counts != nil && !defaults[name] {
					complete = false
					continue
				}
				if !item.SampledAt.IsZero() && item.SampledAt.Before(bucket.UsageCheckedAt) {
					continue
				}
				observed[bucket.ID] = bytes
				timestamps[bucket.ID] = item.SampledAt
			} else {
				unmanaged += bytes
			}
		}
		// Missing analytics is unknown. Never replace a successful inventory with zero.
		complete = complete && len(observed) == len(managedNames)
		err = s.Index.applyCapacitySamples(ctx, account.ID, observed, unmanaged, time.Now(), timestamps, complete)
		for _, id := range locked {
			_ = s.Index.ReleaseBucketMaintenance(context.Background(), id)
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}
