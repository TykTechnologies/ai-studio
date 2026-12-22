package partition

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// lockTimeout bounds the wait for each lock. While a drop waits for its lock
// on the parent, new reads and writes of the table queue behind it, so it
// gives up soon and tries again at the next pass.
const lockTimeout = 2 * time.Second

// managedPartition is an attached partition the Maintainer may drop.
type managedPartition struct {
	OID    uint32
	Name   string
	period period
}

// layout is a parent table and its partitions, as the catalog has them.
type layout struct {
	schema  string
	managed []managedPartition // oldest first
}

func (l layout) covers(p period) bool {
	for _, m := range l.managed {
		if m.period == p {
			return true
		}
	}
	return false
}

// earlierClock is the earlier of this host's clock and the database's. A
// clock running ahead would make rows look older than they are and drop
// them inside their retention; it takes both being wrong for that.
func (m *Maintainer) earlierClock(ctx context.Context) (time.Time, error) {
	var db time.Time
	if err := m.db.WithContext(ctx).Raw("SELECT now()").Scan(&db).Error; err != nil {
		return time.Time{}, err
	}
	if host := time.Now(); host.Before(db) {
		return host, nil
	}
	return db, nil
}

// inTx runs fn in a transaction with the lock timeout set, and with the
// settings under which Postgres prints bounds the way period.bound does.
func (m *Maintainer) inTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, set := range []string{
			fmt.Sprintf("SET LOCAL lock_timeout = %d", lockTimeout.Milliseconds()),
			"SET LOCAL TimeZone = 'UTC'",
			"SET LOCAL DateStyle = 'ISO, MDY'",
		} {
			if err := tx.Exec(set).Error; err != nil {
				return err
			}
		}
		return fn(tx)
	})
}

func (m *Maintainer) inspect(ctx context.Context, t Table) (l layout, err error) {
	var unmanaged []string
	err = m.inTx(ctx, func(tx *gorm.DB) error {
		l, unmanaged, err = readLayout(tx, t)
		return err
	})
	for _, name := range unmanaged {
		if !m.warned[name] {
			m.warned[name] = true
			logger.Warnf("Partition %s of table %s is not managed by Studio's partition maintenance (it was made differently or is being detached); it is left alone and never dropped", name, t.Name)
		}
	}
	return l, err
}

// readLayout reads t's parent and partitions (inside inTx). It fails unless
// the parent is range-partitioned on a single timestamptz column.
func readLayout(tx *gorm.DB, t Table) (l layout, unmanaged []string, err error) {
	var parent struct {
		OID     uint32 `gorm:"column:oid"`
		Schema  string `gorm:"column:schema"`
		KeyedOK bool   `gorm:"column:keyed_ok"`
	}
	res := tx.Raw(`SELECT c.oid, n.nspname AS schema,
		COALESCE(pt.partstrat = 'r' AND pt.partnatts = 1 AND a.atttypid = 'timestamptz'::regtype, false) AS keyed_ok
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_partitioned_table pt ON pt.partrelid = c.oid
		LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = pt.partattrs[0]
		WHERE n.nspname = current_schema() AND c.relname = ? AND c.relkind IN ('r', 'p')`, t.Name).Scan(&parent)
	if res.Error != nil {
		return l, nil, res.Error
	}
	if res.RowsAffected == 0 {
		return l, nil, errors.New("the table does not exist in the current schema")
	}
	if !parent.KeyedOK {
		return l, nil, errors.New("the table is not partitioned by range on one timestamptz column")
	}
	l.schema = parent.Schema

	var children []struct {
		OID   uint32 `gorm:"column:oid"`
		Name  string `gorm:"column:name"`
		Plain bool   `gorm:"column:plain"`
		Bound string `gorm:"column:bound"`
	}
	// inhdetachpending (a DETACH CONCURRENTLY not finished yet) is read
	// through JSON because Postgres 13 does not have it.
	if err := tx.Raw(`SELECT c.oid, c.relname AS name,
		c.relkind = 'r' AND c.relnamespace = p.relnamespace
			AND NOT COALESCE((to_jsonb(i)->>'inhdetachpending')::bool, false) AS plain,
		COALESCE(pg_get_expr(c.relpartbound, c.oid), '') AS bound
		FROM pg_inherits i
		JOIN pg_class c ON c.oid = i.inhrelid
		JOIN pg_class p ON p.oid = i.inhparent
		WHERE i.inhparent = ? ORDER BY c.relname`, parent.OID).Scan(&children).Error; err != nil {
		return l, nil, err
	}
	for _, c := range children {
		p, ok := t.Granularity.managedPeriod(t.Name, c.Name, c.Bound)
		if !ok || !c.Plain {
			unmanaged = append(unmanaged, c.Name)
			continue
		}
		l.managed = append(l.managed, managedPartition{OID: c.OID, Name: c.Name, period: p})
	}
	return l, unmanaged, nil
}

// create adds t's partition for p. It attaches a new table rather than
// using CREATE TABLE ... PARTITION OF, which would lock out readers and
// writers of the parent; ATTACH does not. The columns' identity is left out
// of the copy: rows inserted through the parent take it from there.
func (m *Maintainer) create(ctx context.Context, t Table, schema string, p period) error {
	return m.inTx(ctx, func(tx *gorm.DB) error {
		parent, name := qualified(schema, t.Name), qualified(schema, t.Granularity.partitionName(t.Name, p))
		if err := tx.Exec("CREATE TABLE " + name + " (LIKE " + parent + " INCLUDING ALL EXCLUDING IDENTITY)").Error; err != nil {
			return err
		}
		return tx.Exec("ALTER TABLE " + parent + " ATTACH PARTITION " + name + " " + p.bound()).Error
	})
}

// drop drops part, once it holds the locks under which nothing about it can
// change and has read again that it is the same table, still attached to t
// for the same period. Without CASCADE, so Postgres refuses when something
// else (a view, a foreign key) depends on the partition.
//
// The table's reads and writes are held up for at most lockTimeout, plus the
// catalog reads and the drop itself: with the parent locked, it does not
// wait for a partition someone is using directly.
func (m *Maintainer) drop(ctx context.Context, t Table, schema string, part managedPartition) error {
	return m.inTx(ctx, func(tx *gorm.DB) error {
		name := qualified(schema, part.Name)
		// The parent first, the order writers lock in.
		if err := tx.Exec("LOCK TABLE ONLY " + qualified(schema, t.Name) + " IN ACCESS EXCLUSIVE MODE").Error; err != nil {
			return err
		}
		if err := tx.Exec("LOCK TABLE ONLY " + name + " IN ACCESS EXCLUSIVE MODE NOWAIT").Error; err != nil {
			return err
		}
		locked, _, err := readLayout(tx, t)
		if err != nil {
			return err
		}
		for _, now := range locked.managed {
			if now == part {
				return tx.Exec("DROP TABLE " + name).Error
			}
		}
		return errors.New("it changed since it was inspected; not dropped")
	})
}

// isLockTimeout reports whether err is a lock not granted in time.
func isLockTimeout(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "55P03"
}

// qualified quotes schema.table.
func qualified(schema, table string) string { return quote(schema) + "." + quote(table) }

func quote(ident string) string { return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"` }
