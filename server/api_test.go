package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// webhookKV is a fakeKV with a webhook secret that records which posts were stored.
type webhookKV struct {
	*fakeKV
	stored []int64
}

func (w *webhookKV) GetWebhookSecret() (string, error) { return "secret", nil }
func (w *webhookKV) StorePost(_ string, id int64, _ interface{}) error {
	w.stored = append(w.stored, id)
	return nil
}

func deliver(p *Plugin, chatUsername string, messageID string) int {
	body := `{"update_id":1,"channel_post":{"message_id":` + messageID +
		`,"date":1765000000,"text":"hi","chat":{"id":-100123,"username":"` + chatUsername + `"}}}`
	req := httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(body))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
	rec := httptest.NewRecorder()
	p.handleTelegramWebhook(rec, req)
	return rec.Code
}

func TestWebhookKeepsOnlyTheConfiguredChannel(t *testing.T) {
	p, kv, _ := testPlugin(t)
	store := &webhookKV{fakeKV: kv}
	p.kvstore = store
	p.setConfiguration(&configuration{ChannelID: "channel", TelegramChannelUsername: "@OneTakeAI"})

	assert.Equal(t, http.StatusOK, deliver(p, "onetakeai", "1"))
	assert.Equal(t, http.StatusOK, deliver(p, "someoneelse", "2"))
	assert.Equal(t, http.StatusOK, deliver(p, "", "3"))

	assert.Equal(t, []int64{1}, store.stored)
}

func TestWebhookAcceptsEveryChannelWithoutSetting(t *testing.T) {
	p, kv, _ := testPlugin(t)
	store := &webhookKV{fakeKV: kv}
	p.kvstore = store

	deliver(p, "onetakeai", "1")
	deliver(p, "someoneelse", "2")

	assert.Equal(t, []int64{1, 2}, store.stored)
}
