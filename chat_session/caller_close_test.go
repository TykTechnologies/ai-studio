package chat_session

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/closingvendor"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

func newClosingSession(t *testing.T, db *gorm.DB, name string) *ChatSession {
	t.Helper()
	chat := &models.Chat{
		Name:        name,
		LLM:         &models.LLM{Name: name, Vendor: closingvendor.Name, PrivacyScore: 5, Active: true},
		LLMSettings: &models.LLMSettings{ModelName: "m", MaxLength: 10000},
	}
	require.NoError(t, chat.Create(db))
	user, id := uint(1), name
	cs, err := NewChatSession(chat, ChatMessage, db, services.NewService(db), nil, &user, &id)
	require.NoError(t, err)
	return cs
}

func eventuallyClosed(t *testing.T, v *closingvendor.Vendor, want int) {
	t.Helper()
	assert.Eventually(t, func() bool { return v.Closed() == want }, 5*time.Second, 5*time.Millisecond, "closed %d of %d", v.Closed(), want)
}

// A session closes its vendor client when it stops, also when it stops before
// the client is built, and makes no new one afterwards.
func TestStopClosesTheVendorClient(t *testing.T) {
	v := closingvendor.Register(t)
	db := setupSharedDB(t, "caller-close-stop")

	cs := newClosingSession(t, db, "first")
	require.NoError(t, cs.Start())
	require.Equal(t, 1, v.Built())
	assert.Zero(t, v.Closed(), "a running session keeps its client")
	cs.Stop()
	eventuallyClosed(t, v, 1)
	_, _, err := cs.useCaller()
	assert.Error(t, err)
	assert.Equal(t, 1, v.Built(), "a stopped session builds no client")

	late := newClosingSession(t, db, "late")
	late.Stop()
	_ = late.Start()
	eventuallyClosed(t, v, v.Built())
	assert.Zero(t, v.Misused())
}

// A client in use when the LLM is edited or the session stops is closed only
// when its call has ended.
func TestVendorClientIsClosedAfterItsLastCall(t *testing.T) {
	v := closingvendor.Register(t)
	db := setupSharedDB(t, "caller-close-edit")
	cs := newClosingSession(t, db, "first")
	require.NoError(t, cs.Start())
	t.Cleanup(cs.Stop)
	ask := func(c llms.Model) error {
		_, err := c.GenerateContent(context.Background(), nil)
		return err
	}

	first, releaseFirst, err := cs.useCaller()
	require.NoError(t, err)
	time.Sleep(5 * time.Millisecond)
	require.NoError(t, db.Model(&models.LLM{}).Where("id = ?", cs.chatRef.LLM.ID).Update("name", "Edited").Error)
	second, releaseSecond, err := cs.useCaller()
	require.NoError(t, err)
	require.Equal(t, 2, v.Built(), "the edited LLM gets a new client")
	assert.Zero(t, v.Closed(), "the first call still runs")
	require.NoError(t, ask(first))
	releaseFirst()
	assert.Equal(t, 1, v.Closed())

	cs.Stop()
	require.Eventually(t, func() bool {
		cs.callerMu.Lock()
		defer cs.callerMu.Unlock()
		return cs.caller.Retired()
	}, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, v.Closed(), "the second call still runs")
	require.NoError(t, ask(second))
	releaseSecond()
	assert.Equal(t, 2, v.Closed())
	assert.Zero(t, v.Misused())
}
