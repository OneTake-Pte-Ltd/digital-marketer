package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gorilla/mux"
)

func (p *Plugin) initRouter() *mux.Router {
	router := mux.NewRouter()

	// Telegram webhook bypasses Mattermost auth — Telegram sends unauthenticated requests.
	router.HandleFunc("/telegram/webhook", p.handleTelegramWebhook).Methods(http.MethodPost)

	// All other plugin API routes require a valid Mattermost user session.
	api := router.PathPrefix("/api/v1").Subrouter()
	api.Use(p.MattermostAuthorizationRequired)

	return router
}

func (p *Plugin) handleTelegramWebhook(w http.ResponseWriter, r *http.Request) {
	secret, err := p.kvstore.GetWebhookSecret()
	if err != nil || secret == "" {
		http.Error(w, "webhook not configured", http.StatusServiceUnavailable)
		return
	}
	if r.Header.Get("X-Telegram-Bot-Api-Secret-Token") != secret {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var update telegramUpdate
	if decErr := json.NewDecoder(r.Body).Decode(&update); decErr != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	if update.ChannelPost != nil && !p.acceptsChannel(update.ChannelPost.Chat) {
		// Answered with 200 so Telegram doesn't keep resending it.
		w.WriteHeader(http.StatusOK)
		return
	}

	post := parseUpdate(&update, cetLocation)
	if post == nil {
		w.WriteHeader(http.StatusOK)
		return
	}

	date := post.DateUTC.In(cetLocation).Format("2006-01-02")

	if storeErr := p.kvstore.StorePost(date, post.MessageID, post); storeErr != nil {
		p.API.LogError("Neil: failed to store post", "message_id", post.MessageID, "error", storeErr.Error())
	}
	if idxErr := p.kvstore.AppendToIndex(date, post.MessageID); idxErr != nil {
		p.API.LogError("Neil: failed to append to index", "message_id", post.MessageID, "error", idxErr.Error())
	}

	w.WriteHeader(http.StatusOK)
}

// acceptsChannel reports whether a post comes from the configured Telegram channel.
// With no channel configured, every channel is accepted, as before the setting was used.
func (p *Plugin) acceptsChannel(chat telegramChat) bool {
	want := normalizeChannelUsername(p.getConfiguration().TelegramChannelUsername)
	if want == "" {
		p.API.LogWarn("Neil: Telegram Channel Username is not set; accepting posts from every channel",
			"chat_id", chat.ID, "chat_username", chat.Username)
		return true
	}
	if normalizeChannelUsername(chat.Username) == want {
		return true
	}
	p.API.LogWarn("Neil: ignored a post from another Telegram channel",
		"chat_id", chat.ID, "chat_username", chat.Username, "expected", want)
	return false
}

// normalizeChannelUsername lowercases a channel username and drops a leading "@".
func normalizeChannelUsername(username string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))
}
