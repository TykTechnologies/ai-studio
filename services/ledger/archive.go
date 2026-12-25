package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ArchiveSink archives the raw rows of one UTC day, those of both tables. No
// error means that all of them are in the archive and were checked there: they
// are removed next. Its errors reach the log and the administrators, so they must
// not hold a key or a signed URL.
//
// It runs again for the same day, when a removal failed and for each raw table on
// Postgres, and can run on two replicas at once. By then some or all of the rows
// can be gone, but only after a run without an error or with the archive switched
// off. So a day that is complete in the archive must stay as it is there. On
// Postgres ctx has a deadline: a run that is cut off has to carry on where it
// stopped the next time.
type ArchiveSink func(ctx context.Context, job ArchiveJob) (ArchivedDay, error)

// ArchiveJob is a day to archive.
type ArchiveJob struct {
	DB  *gorm.DB
	Day time.Time
	// To has the values of the keys, not their references.
	To models.LedgerArchive
	// StillWanted returns an error when the setting has changed since. A run asks
	// between its steps.
	StillWanted func(ctx context.Context) error
}

// ArchivedDay is what the archive has of a day.
type ArchivedDay struct {
	Calls int64
}

var archiveSink ArchiveSink

var recordUnarchived = metrics.RecordLedgerUnarchived // except in tests

// RegisterArchiveSink sets the sink of this build, from an init function.
func RegisterArchiveSink(s ArchiveSink) { archiveSink = s }

// Notifier tells the administrators that the archive fails.
type Notifier interface {
	NotifyDirect(id, notifType, title, content string, to uint) error
}

var (
	errNoSink         = errors.New("this build has no ledger archive")
	errArchiveChanged = errors.New("the archive setting was changed meanwhile")
)

// archiver archives a day before its raw rows go.
type archiver struct {
	sink   ArchiveSink
	notify Notifier
	now    func() time.Time // time.Now, except in tests
	// then runs after the archive: only it makes rollups final, so sessions stay
	// open for as long as the archive fails.
	then beforeDayFunc

	mu       sync.Mutex
	notified string           // the date of the last notification
	late     map[string]int64 // by day, the calls reported as not archived
}

// beforeDay is a beforeDayFunc. Only an archive that is switched off lets a day
// go without being archived: one that fails, that this build does not have or
// whose setting cannot be read keeps the rows.
func (a *archiver) beforeDay(ctx context.Context, db *gorm.DB, day time.Time) error {
	got, on, err := a.archive(ctx, db, day)
	if err != nil {
		err = fmt.Errorf("the archive of the context ledger failed: %w", err)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("%w; it ran out of time, and the next run carries on from there", err)
		}
		if !errors.Is(ctx.Err(), context.Canceled) && !errors.Is(err, errArchiveChanged) {
			a.tell(day, err)
		}
		return err
	}
	if err := a.then(ctx, db, day); err != nil || !on {
		return err
	}
	return a.countLate(ctx, db, day, got)
}

func (a *archiver) archive(ctx context.Context, db *gorm.DB, day time.Time) (got ArchivedDay, on bool, err error) {
	stored, err := storedArchive(ctx, db)
	if err != nil {
		return got, false, err
	}
	to, err := models.ParseLedgerArchive(stored)
	if err != nil || to == nil {
		return got, false, err
	}
	if a.sink == nil {
		return got, true, errNoSink
	}
	for name, key := range map[string]*string{"access_key_id": &to.AccessKeyID, "secret_access_key": &to.SecretAccessKey} {
		value := secrets.ResolveRef(*key)
		if value == "" || secrets.CheckCredential(value) != nil {
			return got, true, fmt.Errorf("the secret of %s has no value or cannot be read", name)
		}
		*key = value
	}
	got, err = a.sink(ctx, ArchiveJob{DB: db, Day: day, To: *to, StillWanted: func(ctx context.Context) error {
		if now, err := storedArchive(ctx, db); err != nil {
			return err
		} else if now != stored {
			return errArchiveChanged
		}
		return nil
	}})
	return got, true, err
}

func storedArchive(ctx context.Context, db *gorm.DB) (string, error) {
	var stored []string
	if err := db.WithContext(ctx).Model(&models.LedgerSettings{}).Where("id = ?", 1).Pluck("archive", &stored).Error; err != nil || len(stored) == 0 {
		return "", err
	}
	return stored[0], nil
}

// countLate reports the calls that were stored after their day was archived. A
// finished archive is not added to, so they go without.
func (a *archiver) countLate(ctx context.Context, db *gorm.DB, day time.Time, got ArchivedDay) error {
	var calls int64
	if err := db.WithContext(ctx).Table("ledger_calls").Where("called_at >= ? AND called_at < ?", day, day.AddDate(0, 0, 1)).
		Count(&calls).Error; err != nil {
		return err
	}
	date, late := day.Format(time.DateOnly), calls-got.Calls
	a.mu.Lock()
	defer a.mu.Unlock()
	if known := a.late[date]; late > known {
		if a.late == nil {
			a.late = map[string]int64{}
		}
		a.late[date] = late
		recordUnarchived(late - known)
		logger.Warnf("Context ledger: %d calls of %s came after the day was archived and are not in the archive", late, date)
	}
	return nil
}

// tell notifies the administrators, once a day at most.
func (a *archiver) tell(day time.Time, why error) {
	today := a.now().UTC().Format(time.DateOnly)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.notify == nil || a.notified == today {
		return
	}
	a.notified = today
	text := fmt.Sprintf("The raw rows of %s could not be archived: %v.\n\n"+
		"AI Studio tries again every few minutes. Until the archive works, the raw rows of this day and of the days that expire after it stay in the database, which keeps growing.\n\n"+
		"If the archive cannot be repaired, switch it off in the context ledger's settings. The expired days are then removed without being archived, and cannot be recovered.",
		day.Format(time.DateOnly), why)
	// Not here: an email can take long, and no partitions are made meanwhile.
	safe.Go("context ledger archive notification", func() {
		if err := a.notify.NotifyDirect("ledger-archive-failed-"+today, "ledger", "The context ledger's archive fails", text, models.NotifyAdmins); err != nil {
			logger.Errorf("Context ledger: the administrators could not be told that the archive fails: %v", err)
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.notified == today {
				a.notified = ""
			}
		}
	})
}

var (
	bucketName    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionName    = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	archivePrefix = regexp.MustCompile(`^[A-Za-z0-9!_.*'()=/-]{0,512}$`)
)

// archive adds a change of the archive to set, or refuses it.
func (o Optional) archive(now models.LedgerSettings, set map[string]any) error {
	stored, err := models.ParseLedgerArchive(now.Archive)
	if o.Archive == nil {
		if err != nil {
			return fmt.Errorf("%w: %v; send an empty archive to switch it off", ErrInvalidSettings, err)
		}
		return nil
	}
	if *o.Archive == (models.LedgerArchive{ID: o.Archive.ID}) {
		set["archive"] = "" // needs neither the bucket nor the secrets, nor a sink
		return nil
	}
	if archiveSink == nil {
		return fmt.Errorf("%w: %v", ErrInvalidSettings, errNoSink)
	}
	to := *o.Archive
	to.Prefix = strings.Trim(to.Prefix, "/")
	to.Endpoint = ArchiveEndpoint(to.Endpoint)
	if err := checkArchive(to); err != nil {
		return fmt.Errorf("%w: archive.%v", ErrInvalidSettings, err)
	}
	to.ID = uuid.NewString()
	if stored != nil {
		to.ID = stored.ID
	}
	b, err := json.Marshal(to)
	if err != nil {
		return err
	}
	set["archive"] = string(b)
	return nil
}

// ArchiveEndpoint is an endpoint as it is stored.
func ArchiveEndpoint(v string) string { return strings.TrimRight(v, "/") }

func checkArchive(a models.LedgerArchive) error {
	switch {
	case !bucketName.MatchString(a.Bucket):
		return errors.New("bucket is not a bucket's name")
	case !regionName.MatchString(a.Region):
		return errors.New("region is required, such as us-east-1, also for stores that are not AWS")
	case !archivePrefix.MatchString(a.Prefix) || strings.Contains("/"+a.Prefix+"/", "/../") || strings.Contains("/"+a.Prefix+"/", "/./") || strings.Contains(a.Prefix, "//"):
		return errors.New("prefix may have letters, digits, / and !_.*'()=- only")
	case !secretRef(a.AccessKeyID):
		return errors.New("access_key_id must be a secret, as $SECRET/NAME")
	case !secretRef(a.SecretAccessKey):
		return errors.New("secret_access_key must be a secret, as $SECRET/NAME")
	}
	if a.Endpoint == "" {
		return nil
	}
	u, err := url.Parse(a.Endpoint)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("endpoint must be a URL such as https://s3.example.com, without a path")
	}
	// The address behind a name is checked when the archive connects.
	if err := netguard.ValidateUpstreamURL(u); err != nil {
		return fmt.Errorf("endpoint: %w", err)
	}
	return nil
}

func secretRef(v string) bool {
	name, ok := models.SecretNameFromReference(v)
	return ok && !strings.ContainsAny(name, "/") && strings.TrimSpace(name) != ""
}
