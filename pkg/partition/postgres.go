package partition

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// fallbackLockTimeout bounds the wait for a lock on the DEFAULT partition,
// while holding one on the parent. A transaction that has read the table and
// then writes to it deadlocks with that; giving up before Postgres looks for
// deadlocks (deadlock_timeout, 1 second by default) keeps it from being
// aborted for that.
const fallbackLockTimeout = 500 * time.Millisecond

// managedPartition is an attached partition the Maintainer may drop.
type managedPartition struct {
	OID    uint32
	Name   string
	size   Granularity
	period period
}

// layout is a parent table and its partitions, as the catalog has them.
type layout struct {
	schema   string
	key      string             // the column it is partitioned by
	managed  []managedPartition // oldest first
	fallback string             // the DEFAULT partition, or ""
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
		Key     string `gorm:"column:key"`
		KeyedOK bool   `gorm:"column:keyed_ok"`
	}
	res := tx.Raw(`SELECT c.oid, n.nspname AS schema, COALESCE(a.attname, '') AS key,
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
	l.schema, l.key = parent.Schema, parent.Key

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
		if c.Plain && c.Bound == "DEFAULT" {
			l.fallback = c.Name
			continue
		}
		size := Day
		p, ok := size.managedPeriod(t.Name, c.Name, c.Bound)
		if !ok {
			size = Month
			p, ok = size.managedPeriod(t.Name, c.Name, c.Bound)
		}
		if !ok || !c.Plain {
			unmanaged = append(unmanaged, c.Name)
			continue
		}
		l.managed = append(l.managed, managedPartition{OID: c.OID, Name: c.Name, size: size, period: p})
	}
	slices.SortFunc(l.managed, func(a, b managedPartition) int { return a.period.from.Compare(b.period.from) })
	return l, unmanaged, nil
}

// create adds t's partition for w. It attaches a new table rather than
// using CREATE TABLE ... PARTITION OF, which would lock out readers and
// writers of the parent; ATTACH does not. The columns' identity is left out
// of the copy: rows inserted through the parent take it from there.
//
// With a DEFAULT partition, its rows for the period move to the new one first
// (moved says how many), as Postgres refuses the partition otherwise. The
// table's writers wait from before that until the end: a row sent to the
// DEFAULT partition meanwhile would be refused once the new one is attached.
func (m *Maintainer) create(ctx context.Context, t Table, have layout, w sizedPeriod) (moved int64, err error) {
	err = m.inTx(ctx, func(tx *gorm.DB) error {
		parent, name := qualified(have.schema, t.Name), qualified(have.schema, w.size.partitionName(t.Name, w.period))
		if have.fallback != "" {
			if err := lockWithDefault(tx, t, have); err != nil {
				return err
			}
		}
		if err := tx.Exec("CREATE TABLE " + name + " (LIKE " + parent + " INCLUDING ALL EXCLUDING IDENTITY)").Error; err != nil {
			return err
		}
		if have.fallback != "" {
			if moved, err = moveRows(tx, have, name, w.period); err != nil {
				return fmt.Errorf("move rows out of the DEFAULT partition: %w", err)
			}
		}
		return tx.Exec("ALTER TABLE " + parent + " ATTACH PARTITION " + name + " " + w.period.bound()).Error
	})
	return moved, err
}

// lockWithDefault holds up t's writers, then everyone's use of its DEFAULT
// partition, which ATTACH locks as well. The parent first, the order writers
// lock in.
func lockWithDefault(tx *gorm.DB, t Table, have layout) error {
	if err := tx.Exec("LOCK TABLE ONLY " + qualified(have.schema, t.Name) + " IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
		return err
	}
	if err := tx.Exec(fmt.Sprintf("SET LOCAL lock_timeout = %d", fallbackLockTimeout.Milliseconds())).Error; err != nil {
		return err
	}
	if err := tx.Exec("LOCK TABLE ONLY " + qualified(have.schema, have.fallback) + " IN ACCESS EXCLUSIVE MODE").Error; err != nil {
		return err
	}
	locked, _, err := readLayout(tx, t)
	if err != nil {
		return err
	}
	if locked.fallback != have.fallback {
		return errors.New("its DEFAULT partition changed since it was inspected")
	}
	return nil
}

// moveRows moves the DEFAULT partition's rows for p to the table called name.
// By column name: a table attached as a partition can have its columns in
// another order.
func moveRows(tx *gorm.DB, have layout, name string, p period) (int64, error) {
	from := qualified(have.schema, have.fallback)
	var names []string
	if err := tx.Raw(`SELECT attname FROM pg_attribute WHERE attrelid = ?::regclass
		AND attnum > 0 AND NOT attisdropped AND attgenerated = '' ORDER BY attnum`, from).Scan(&names).Error; err != nil {
		return 0, err
	}
	for i := range names {
		names[i] = quote(names[i])
	}
	columns, key := strings.Join(names, ", "), quote(have.key)
	res := tx.Exec("WITH moved AS (DELETE FROM "+from+" WHERE "+key+" >= ? AND "+key+" < ? RETURNING "+columns+")"+
		" INSERT INTO "+name+" ("+columns+") SELECT "+columns+" FROM moved", p.from, p.to)
	return res.RowsAffected, res.Error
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
