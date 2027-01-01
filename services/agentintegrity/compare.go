package agentintegrity

import (
	"bytes"
	"context"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Why the text of an instruction file is not compared with an earlier one.
const (
	// NoComparisonPart: the agent sent only the lines that changed.
	NoComparisonPart = "only_changed_lines"
	// NoComparisonEarlier: the request has no earlier text of the file. An agent
	// that compacts a conversation takes it out.
	NoComparisonEarlier = "no_earlier_text"
	// NoComparisonCut: the capture redacted or shortened the request, and the earlier
	// text with it or possibly with it.
	NoComparisonCut = "redacted_or_cut"
	// NoComparisonNone: no captured request is kept of a session of the alert.
	NoComparisonNone = "not_captured"
)

// maxComparedSessions is how many sessions of an alert are looked at. The first one
// is nearly always the one in which the file changed.
const maxComparedSessions = 3

// EarlierContent is the text that a version is compared with.
type EarlierContent struct {
	Content
	// Approved: this text is approved, now and in the version's namespace.
	Approved bool `json:"approved"`
	// MaybePasted: its place in the request does not show that it was the file, so
	// the user may have pasted it.
	MaybePasted bool `json:"maybe_pasted"`
}

// FileContent is the text of an instruction file's version with an earlier one of
// the same path, or why there is none.
type FileContent struct {
	Current      Content
	Earlier      *EarlierContent
	NoComparison string // "" with Earlier, and without a text to compare
}

// ReadFileContent reads the text of the version that an alert is about, and compares
// it with an earlier text of the file in the same request: agents keep what they sent
// before in the conversation. It looks nowhere else. Another session can have another
// repository at the same path.
//
// The request is that of a session of the alert. The version's last call can be one
// of a session that began with this version.
func ReadFileContent(ctx context.Context, db *gorm.DB, p Payloads, viewer agenttracing.Viewer, meta agenttracing.AccessMeta, alertID uint, v models.IntegrityVersionView) (FileContent, error) {
	if !viewer.CanReadContent {
		return FileContent{Current: Content{State: ContentForbidden}}, nil
	}
	db = db.WithContext(ctx)
	keys, err := models.LedgerKeys(db)
	if err != nil {
		return FileContent{}, err
	}
	sessions, err := models.ListCapturedAlertSessions(db, alertID, maxComparedSessions)
	if err != nil {
		return FileContent{}, err
	}
	var first *FileContent
	captured := false
	for _, s := range sessions {
		key := keys[v.KeyID]
		if key == nil {
			break
		}
		c, err := readCaptured(ctx, p, viewer, meta, s.AppID, s.SpanID)
		if err != nil {
			return FileContent{}, err
		}
		if c.state != "" {
			continue
		}
		captured = true
		out, err := compareFile(db, key, c, v, s.PathHash)
		if err != nil {
			return FileContent{}, err
		}
		if out != nil && out.Earlier != nil {
			return *out, nil
		}
		if first == nil {
			first = out
		}
	}
	if first != nil {
		return *first, nil
	}
	current, err := ReadContent(ctx, db, p, viewer, meta, models.IntegrityInstructionFile, v)
	if err != nil {
		return FileContent{}, err
	}
	out := FileContent{Current: current}
	if current.State == ContentShown {
		if out.NoComparison = NoComparisonNone; captured {
			out.NoComparison = NoComparisonCut // a session has its request, without this text
		}
	}
	return out, nil
}

// compareFile finds the version in a request, under the path with pathHash, and the
// text of that path to compare it with. It returns nil if the request does not have
// the version.
func compareFile(db *gorm.DB, key *contextledger.Key, c capturedRequest, v models.IntegrityVersionView, pathHash []byte) (*FileContent, error) {
	current, before := filesBefore(key, c.body, v.Hash, pathHash)
	if current == nil {
		return nil, nil
	}
	out := &FileContent{Current: Content{State: ContentShown, Text: written(current.Text())}}
	if current.Partial() {
		out.NoComparison = NoComparisonPart
		return out, nil
	}
	if len(before) == 0 {
		if out.NoComparison = NoComparisonEarlier; c.cut {
			out.NoComparison = NoComparisonCut
		}
		return out, nil
	}
	hashes := make([][]byte, len(before))
	for i := range before {
		h := key.File(&before[i])
		hashes[i] = h[:]
	}
	known, err := models.InstructionFileStatuses(db, v, hashes)
	if err != nil {
		return nil, err
	}
	// What was approved is what an administrator has looked at. Else it is the last
	// text that was the file for sure. The gateway reported each text it got, so one
	// that is not known is not what was sent: the capture redacted or shortened it.
	best, rank := -1, 0
	for i := range before {
		r := 0
		switch status, ok := known[string(hashes[i])]; {
		case !ok:
			continue
		case status == models.IntegrityApproved:
			r = 3
		case before[i].Confidence == contextledger.ConfidenceHigh:
			r = 2
		default:
			r = 1
		}
		if r >= rank {
			best, rank = i, r
		}
	}
	if best < 0 {
		out.NoComparison = NoComparisonCut
		return out, nil
	}
	out.Earlier = &EarlierContent{Content: Content{State: ContentShown, Text: written(before[best].Text())},
		Approved: rank == 3, MaybePasted: before[best].Confidence != contextledger.ConfidenceHigh}
	return out, nil
}

// filesBefore finds the file with a content and a path in a request, and the other
// texts of this path before it, in their order.
func filesBefore(key *contextledger.Key, body, content, pathHash []byte) (current *contextledger.File, before []contextledger.File) {
	body = withoutBlobs(body)
	for _, format := range formats {
		req, err := contextledger.ReadRequest(format, body)
		if err != nil {
			continue
		}
		files, _ := contextledger.InstructionFiles(req.Messages, 0, contextledger.MaxFiles)
		files = slices.DeleteFunc(files, func(f contextledger.File) bool {
			h := key.FilePath(&f)
			return !bytes.Equal(h[:], pathHash)
		})
		at := slices.IndexFunc(files, func(f contextledger.File) bool {
			h := key.File(&f)
			return bytes.Equal(h[:], content)
		})
		if at < 0 {
			continue
		}
		return &files[at], slices.DeleteFunc(files[:at:at], func(f contextledger.File) bool { return f.Partial() })
	}
	return nil, nil
}
