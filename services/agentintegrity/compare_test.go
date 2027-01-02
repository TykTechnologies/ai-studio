package agentintegrity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// fileAlerts has calls with instruction files, and what agent tracing captured of
// them.
type fileAlerts struct {
	t    *testing.T
	db   *gorm.DB
	id   int32
	key  *contextledger.Key
	now  time.Time
	cut  bool
	err  error
	body map[string]string // by span
	read []string          // the spans that were read
}

func newFileAlerts(t *testing.T) *fileAlerts {
	t.Helper()
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	require.NoError(t, db.AutoMigrate(models.AgentTraceModels()...))
	id, secret, err := models.CurrentLedgerKey(db)
	require.NoError(t, err)
	key, err := contextledger.NewKey(id, secret)
	require.NoError(t, err)
	return &fileAlerts{t: t, db: db, id: int32(id), key: key, now: time.Now().UTC().Add(-time.Hour), body: map[string]string{}}
}

func (f *fileAlerts) GetPayload(_ context.Context, _ agenttracing.Viewer, _ uint, span []byte, _ agenttracing.PayloadQuery, _ agenttracing.AccessMeta) (any, error) {
	f.read = append(f.read, string(span))
	if f.err != nil {
		return nil, f.err
	}
	body, ok := f.body[string(span)]
	if !ok {
		return nil, agenttracing.ErrNotFound
	}
	return map[string]any{"content": body, "truncated": f.cut}, nil
}

// call stores a call of a session: the files of its request, those with changed in
// their text as changed in the session, and the request as it is captured.
func (f *fileAlerts) call(namespace, span, format, sent, captured, changed string) {
	f.t.Helper()
	req, err := contextledger.ReadRequest(format, []byte(sent))
	require.NoError(f.t, err)
	files, _ := contextledger.InstructionFiles(req.Messages, 0, contextledger.MaxFiles)
	require.NotEmpty(f.t, files)
	f.now = f.now.Add(time.Minute)
	c := &models.LedgerCallRows{AgentType: "claude_code", SpanID: []byte(span),
		Call: &models.LedgerCall{CalledAt: f.now, AppID: 3, SessionID: "session of " + span, WireFormat: format, KeyID: f.id, EdgeNamespace: &namespace}}
	for i := range files {
		hash, path := f.key.File(&files[i]), f.key.FilePath(&files[i])
		s := models.FileSighting{Name: files[i].Name, HashVersion: contextledger.FilesVersion, Hash: hash[:], PathHash: path[:], Flags: files[i].Flags, Confidence: string(files[i].Confidence)}
		if changed != "" && strings.Contains(files[i].Text(), changed) {
			s.Flags = append(s.Flags, contextledger.FlagChanged)
		}
		c.Files = append(c.Files, s)
	}
	require.NoError(f.t, f.db.Transaction(func(tx *gorm.DB) error {
		_, err := models.StoreInstructionFiles(tx, []*models.LedgerCallRows{c}, f.now)
		return err
	}))
	if captured != "" {
		f.body[span] = captured
		require.NoError(f.t, f.db.Create(&models.AgentTracePayload{ID: span, AppID: 3, SpanID: []byte(span), Part: agenttrace.PartRequest, CreatedAt: f.now, ExpiresAt: f.now}).Error)
	}
}

// version is the version of a file with this text.
func (f *fileAlerts) version(name, text string, partial bool) models.IntegrityVersionView {
	f.t.Helper()
	versions, _, err := models.ListIntegrityVersions(f.db, models.IntegrityVersionFilter{Kind: models.IntegrityInstructionFile, Namespace: models.DefaultNamespace, Name: name}, 0, 100)
	require.NoError(f.t, err)
	for _, v := range versions {
		for _, body := range f.body {
			for _, format := range formats {
				req, err := contextledger.ReadRequest(format, withoutBlobs([]byte(body)))
				if err != nil {
					continue
				}
				files, _ := contextledger.InstructionFiles(req.Messages, 0, contextledger.MaxFiles)
				for i := range files {
					if h := f.key.File(&files[i]); bytes.Equal(h[:], v.Hash) && strings.Contains(files[i].Text(), text) && files[i].Partial() == partial {
						return v
					}
				}
			}
		}
	}
	require.Fail(f.t, "no version", "%s %q", name, text)
	return models.IntegrityVersionView{}
}

func (f *fileAlerts) approve(name, text string) {
	f.t.Helper()
	v := f.version(name, text, false)
	_, err := models.ApproveIntegrityVersion(f.db, models.IntegrityInstructionFile, v.ID, v.Flags, 1, f.now)
	require.NoError(f.t, err)
}

func (f *fileAlerts) compare(v models.IntegrityVersionView) FileContent {
	f.t.Helper()
	var alert models.IntegrityAlert
	require.NoError(f.t, f.db.Where("kind = ? AND version_id = ?", models.IntegrityInstructionFile, v.ID).Take(&alert).Error)
	f.read = nil
	out, err := ReadFileContent(f.t.Context(), f.db, f, agenttracing.Viewer{CanReadContent: true}, agenttracing.AccessMeta{}, alert.ID, v)
	require.NoError(f.t, err)
	return out
}

func earlier(text string, approved, pasted bool) *EarlierContent {
	return &EarlierContent{Content: Content{State: ContentShown, Text: text}, Approved: approved, MaybePasted: pasted}
}

// The requests that Claude Code and Codex send when a file was edited and the session
// resumed, with what agent tracing has in place of signatures and encrypted reasoning.
func TestReadFileContent_Recorded(t *testing.T) {
	sealed := regexp.MustCompile(`"(signature|encrypted_content)": ?"[^"]+"`)
	for client, c := range map[string]struct{ format, run, name, old, edited string }{
		"claude-code-2.1.358": {contextledger.FormatAnthropic, "cc-IA3-edited-resume", "CLAUDE.md", "ROOT-FILE: use tabs.", "ROOT-FILE-EDITED: use spaces."},
		"codex-cli-0.180.0":   {contextledger.FormatOpenAIResponses, "cx-IA3-edited-resume", "AGENTS.md", "AGENTS-ROOT: use tabs.", "AGENTS-ROOT-EDITED: use spaces."},
	} {
		t.Run(client, func(t *testing.T) {
			raw, err := os.ReadFile("../../testdata/agent_tracing/harness/" + client + "/instructions.jsonl")
			require.NoError(t, err)
			var sent string
			for line := range bytes.Lines(raw) {
				var r struct {
					Run  string
					Body json.RawMessage
				}
				require.NoError(t, json.Unmarshal(line, &r))
				if r.Run == c.run {
					// The recording has only the length of the block after Codex's files.
					sent = regexp.MustCompile(`"<str:3\d\d>"`).ReplaceAllString(string(r.Body), `"<environment_context>"`)
					break
				}
			}
			require.NotEmpty(t, sent)
			require.Regexp(t, sealed, sent)
			captured := sealed.ReplaceAllString(sent, `"$1": {"$$tyk_blob": {"media_type": "application/octet-stream", "bytes": 9}}`)
			require.Contains(t, captured, `{"$tyk_blob"`)

			f := newFileAlerts(t)
			f.call(models.DefaultNamespace, "resumed", c.format, sent, captured, c.edited)
			v := f.version(c.name, c.edited, false)
			for _, approved := range []bool{false, true} {
				if approved {
					f.approve(c.name, c.old)
				}
				got := f.compare(v)
				assert.Equal(t, ContentShown, got.Current.State)
				assert.Contains(t, got.Current.Text, c.edited)
				require.NotNil(t, got.Earlier, got.NoComparison)
				assert.Contains(t, got.Earlier.Text, c.old)
				assert.NotContains(t, got.Earlier.Text, c.edited)
				assert.Equal(t, approved, got.Earlier.Approved)
				assert.False(t, got.Earlier.MaybePasted)
				assert.Empty(t, got.NoComparison)
				assert.Equal(t, []string{"resumed"}, f.read, "both texts are in one request, so there is one audit record")
			}
		})
	}
}

// conversation is a request of Claude Code whose messages have these texts.
func conversation(texts ...string) string {
	type m = map[string]any
	content := []any{}
	for _, text := range texts {
		content = append(content, m{"type": "text", "text": text})
	}
	body, err := json.Marshal(m{"messages": []any{m{"role": "user", "content": content}}})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// atStart and reread are the blocks for files at the start of a session and after a
// resume: a path and a text each.
func atStart(files ...string) string {
	return "<system-reminder>\nCodebase and user instructions are shown below." + blocks(files) + "\n</system-reminder>"
}

func reread(files ...string) string {
	return "<system-reminder>\nInstruction files were re-read when this session started" + blocks(files) + "\n</system-reminder>"
}

func blocks(files []string) (out string) {
	for i := 0; i < len(files); i += 2 {
		out += fmt.Sprintf("\n\nContents of %s (project instructions, checked into the codebase):\n\n%s", files[i], files[i+1])
	}
	return out
}

func TestReadFileContent(t *testing.T) {
	const a, b = "/w/a/CLAUDE.md", "/w/b/CLAUDE.md"
	shown := func(text string) Content { return Content{State: ContentShown, Text: text} }
	one := func(f *fileAlerts, sent, captured string) FileContent {
		f.call(models.DefaultNamespace, "s", contextledger.FormatAnthropic, sent, captured, "new")
		return f.compare(f.version("CLAUDE.md", "new", false))
	}

	t.Run("only the same path", func(t *testing.T) {
		f := newFileAlerts(t)
		sent := conversation(atStart(a, "rules of a", b, "rules of b"), reread(b, "new rules of b"))
		assert.Equal(t, FileContent{Current: shown("new rules of b"), Earlier: earlier("rules of b", false, false)}, one(f, sent, sent))
		f.approve("CLAUDE.md", "rules of a")
		assert.Equal(t, earlier("rules of b", false, false), f.compare(f.version("CLAUDE.md", "new", false)).Earlier, "the approved one is of another path")

		f = newFileAlerts(t)
		sent = conversation(atStart(a, "rules of a", "/w/A/CLAUDE.md", "rules of A"), reread(b, "new rules of b"))
		assert.Equal(t, FileContent{Current: shown("new rules of b"), NoComparison: NoComparisonEarlier}, one(f, sent, sent))
	})

	t.Run("the same text at two paths", func(t *testing.T) {
		f := newFileAlerts(t)
		sent := conversation(atStart(a, "new", b, "rules of b"), reread(b, "new"))
		f.call(models.DefaultNamespace, "s", contextledger.FormatAnthropic, sent, sent, "new")
		pathHash := f.key.FilePath(&contextledger.File{Name: "CLAUDE.md", Path: b})
		require.NoError(t, f.db.Model(&models.IntegrityAlertSession{}).Where("1 = 1").Update("path_hash", pathHash[:]).Error)
		assert.Equal(t, earlier("rules of b", false, false), f.compare(f.version("CLAUDE.md", "new", false)).Earlier)
	})

	t.Run("the last approved one, in this namespace", func(t *testing.T) {
		f := newFileAlerts(t)
		sent := conversation(atStart(a, "first"), reread(a, "second"), reread(a, "third"), reread(a, "new"), reread(a, "later"))
		assert.Equal(t, earlier("first", false, false), one(f, sent, sent).Earlier, "the others may be pasted")
		v := f.version("CLAUDE.md", "new", false)
		f.approve("CLAUDE.md", "first")
		assert.Equal(t, earlier("first", true, false), f.compare(v).Earlier)
		f.approve("CLAUDE.md", "second")
		assert.Equal(t, earlier("second", true, true), f.compare(v).Earlier)
		f.approve("CLAUDE.md", "later")
		assert.Equal(t, earlier("second", true, true), f.compare(v).Earlier, "it came after the version")

		f = newFileAlerts(t)
		f.call("other", "o", contextledger.FormatAnthropic, sent, "", "")
		require.NoError(t, f.db.Model(&models.InstructionFileVersion{}).Where("namespace = ?", "other").Update("status", models.IntegrityApproved).Error)
		assert.Equal(t, earlier("first", false, false), one(f, sent, sent).Earlier)
	})

	t.Run("a pasted text", func(t *testing.T) {
		f := newFileAlerts(t)
		sent := conversation("hi", "yes", atStart(a, "pasted"), atStart(a, "new"))
		assert.Equal(t, earlier("pasted", false, true), one(f, sent, sent).Earlier)
		f = newFileAlerts(t)
		sent = conversation(atStart(a, "real"), "hi", atStart(a, "pasted"), atStart(a, "new"))
		assert.Equal(t, earlier("real", false, false), one(f, sent, sent).Earlier)
	})

	t.Run("no comparison", func(t *testing.T) {
		f := newFileAlerts(t)
		sent := conversation(atStart(a, "new"), "a summary")
		assert.Equal(t, FileContent{Current: shown("new"), NoComparison: NoComparisonEarlier}, one(f, sent, sent), "compacted")
		f.cut = true
		assert.Equal(t, NoComparisonCut, f.compare(f.version("CLAUDE.md", "new", false)).NoComparison)

		f = newFileAlerts(t)
		sent = conversation(atStart(a, "mail me@example.com"), reread(a, "new"))
		got := one(f, sent, strings.Replace(sent, "me@example.com", "[REDACTED:EMAIL]", 1))
		assert.Equal(t, FileContent{Current: shown("new"), NoComparison: NoComparisonCut}, got, "the earlier text is not what was sent")

		v := f.version("CLAUDE.md", "new", false)
		f.body["s"] = strings.Replace(sent, "new", "[REDACTED]", 1)
		assert.Equal(t, FileContent{Current: Content{State: ContentDiffers}}, f.compare(v))
	})

	t.Run("only the changed lines", func(t *testing.T) {
		f := newFileAlerts(t)
		body, err := json.Marshal(map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": atStart(a, "old")}}},
			map[string]any{"role": "system", "content": "Note: " + a + " changed on disk since you last read it. Here are the lines (shown with line numbers):\n1\tnew"},
		}})
		require.NoError(t, err)
		f.call(models.DefaultNamespace, "s", contextledger.FormatAnthropic, string(body), string(body), "new")
		assert.Equal(t, FileContent{Current: shown("1\tnew"), NoComparison: NoComparisonPart}, f.compare(f.version("CLAUDE.md", "new", true)))

		// Nor is a later version compared with those lines.
		f = newFileAlerts(t)
		body, err = json.Marshal(map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": atStart(a, "old")}}},
			map[string]any{"role": "system", "content": "Note: " + a + " changed on disk since you last read it. Here are the lines (shown with line numbers):\n1\tsome"},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": reread(a, "new")}}},
		}})
		require.NoError(t, err)
		assert.Equal(t, earlier("old", false, false), one(f, string(body), string(body)).Earlier)
	})

	t.Run("sessions", func(t *testing.T) {
		f := newFileAlerts(t)
		changed, fresh := conversation(atStart(a, "old"), reread(a, "new")), conversation(atStart(a, "new"))
		f.call(models.DefaultNamespace, "s1", contextledger.FormatAnthropic, changed, changed, "new")
		f.now = f.now.Add(2 * time.Hour)
		f.call(models.DefaultNamespace, "s2", contextledger.FormatAnthropic, fresh, fresh, "")
		v := f.version("CLAUDE.md", "new", false)
		require.Equal(t, "s2", string(v.LastSpanID))
		assert.Equal(t, earlier("old", false, false), f.compare(v).Earlier, "the last call is of a session that began with the version")
		assert.Equal(t, []string{"s1"}, f.read)

		require.NoError(t, f.db.Where("id = ?", "s1").Delete(&models.AgentTracePayload{}).Error)
		assert.Equal(t, NoComparisonEarlier, f.compare(v).NoComparison)
		s2 := f.body["s2"]
		v.LastSpanID = []byte("last")
		f.body = map[string]string{"last": s2}
		assert.Equal(t, FileContent{Current: shown("new"), NoComparison: NoComparisonNone}, f.compare(v), "the session's capture has no content")
		f.body["s2"] = conversation(atStart(a, "ne[REDACTED]"))
		assert.Equal(t, FileContent{Current: shown("new"), NoComparison: NoComparisonCut}, f.compare(v), "the session's request does not have the text")
		v.LastSpanID, f.body = []byte("s2"), map[string]string{"s2": s2}
		require.NoError(t, f.db.Where("1 = 1").Delete(&models.AgentTracePayload{}).Error)
		assert.Equal(t, FileContent{Current: shown("new"), NoComparison: NoComparisonNone}, f.compare(v), "the last call has its request still")
		f.body = nil
		assert.Equal(t, FileContent{Current: Content{State: ContentNone}}, f.compare(v))
	})

	t.Run("rights and audit", func(t *testing.T) {
		f := newFileAlerts(t)
		sent := conversation(atStart(a, "old"), reread(a, "new"))
		one(f, sent, sent)
		v := f.version("CLAUDE.md", "new", false)
		f.read = nil
		got, err := ReadFileContent(t.Context(), f.db, f, agenttracing.Viewer{}, agenttracing.AccessMeta{}, 1, v)
		require.NoError(t, err)
		assert.Equal(t, FileContent{Current: Content{State: ContentForbidden}}, got)
		assert.Empty(t, f.read)
		f.err = agenttracing.ErrForbidden
		assert.Equal(t, FileContent{Current: Content{State: ContentForbidden}}, f.compare(v))
		f.err = agenttracing.ErrAuditUnavailable
		got, err = ReadFileContent(t.Context(), f.db, f, agenttracing.Viewer{CanReadContent: true}, agenttracing.AccessMeta{}, 1, v)
		assert.ErrorIs(t, err, agenttracing.ErrAuditUnavailable, "no text without its audit record")
		assert.Equal(t, FileContent{}, got)
	})
}

// The same edit in another session is the version that was approved, also when the
// agent says how many tokens that session has left. The page shows the file's lines
// only.
func TestReadFileContent_ChangeInTwoSessions(t *testing.T) {
	recording, err := os.ReadFile("../../testdata/agent_tracing/harness/claude-code-2.1.358/notices.jsonl")
	require.NoError(t, err)
	requests := map[string]string{}
	for line := range strings.Lines(string(recording)) {
		var r struct {
			Run  string
			Body json.RawMessage
		}
		require.NoError(t, json.Unmarshal([]byte(line), &r))
		requests[r.Run] = string(r.Body)
	}
	const changed = "SVC-LINE-20: changed."
	f := newFileAlerts(t)
	call := func(run string) {
		require.Contains(t, requests[run], "tokens left", run)
		f.call(models.DefaultNamespace, run, contextledger.FormatAnthropic, requests[run], requests[run], changed)
	}
	alerts := func() (out []models.IntegrityAlert) {
		require.NoError(t, f.db.Where("kind = ? AND status = ?", models.IntegrityInstructionFile, models.IntegrityAlertOpen).Find(&out).Error)
		return out
	}

	call("cc-IK1-edit")
	require.Len(t, alerts(), 1)
	v := f.version("CLAUDE.md", changed, true)
	assert.Equal(t, v.ID, alerts()[0].VersionID)
	got := f.compare(v)
	assert.Equal(t, NoComparisonPart, got.NoComparison)
	assert.Contains(t, got.Current.Text, "20\t"+changed)
	assert.NotContains(t, got.Current.Text, "tokens left")

	_, err = models.ApproveIntegrityVersion(f.db, models.IntegrityInstructionFile, v.ID, v.Flags, 1, f.now)
	require.NoError(t, err)
	require.Empty(t, alerts())
	for _, run := range []string{"cc-IK2-edit", "cc-IK4-two-files", "cc-IK5-hook"} {
		call(run)
		assert.Empty(t, alerts(), run)
	}
}
