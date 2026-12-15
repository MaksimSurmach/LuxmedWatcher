package bot

import (
	"context"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/internal/i18n"
)

// Before onboarding, only an assigned profile or an already verified
// secondary identity may use a browser-enabled bot.
func (b *Bot) permittedChat(ctx context.Context, id int64) bool {
	if b.cfg.AllowUnassigned || b.cfg.Browsers == nil || b.cfg.Browsers[id] != nil {
		return true
	}
	u, err := b.db.UserByTelegramID(ctx, id)
	return err == nil && u.IsActive() && u.TelegramChatID == id && b.cfg.Browsers[u.ProfileKey] != nil
}

// Handle in a verified private chat, before /start can provision a new owner.
// The code never identifies a user by itself. Only Telegram supplies the ID.
func (b *Bot) linkCommand(ctx context.Context, m *tgbotapi.Message) bool {
	if b.cfg.Engine == nil || !m.IsCommand() {
		return false
	}
	id := m.From.ID
	subject := strconv.FormatInt(id, 10)
	var answer string
	if m.Text != "/id" && !strings.HasPrefix(m.Text, "/link ") {
		return false
	}
	if state := b.getFlow(id); state != nil && state.receivesCredential(m.Command()) {
		return false
	}
	switch m.Command() {
	case "id":
		answer = subject
	case "link":
		proof := strings.TrimSpace(m.CommandArguments())
		_, err := b.api.Request(tgbotapi.NewDeleteMessage(id, m.MessageID))
		key := "link.failed"
		if err == nil && !b.cfg.AdminTelegramIDs[id] && len(proof) > 0 && len(proof) <= 128 && b.cfg.Engine.ConfirmLink(ctx, "telegram", subject, proof) == nil {
			key = "link.done"
			b.clearFlow(id)
		}
		answer = b.catalog.T(i18n.Normalize(m.From.LanguageCode, b.cfg.DefaultLocale), key)
	default:
		return false
	}
	if _, err := b.api.Send(tgbotapi.NewMessage(id, answer)); err != nil {
		b.logger.Warn("Telegram account link reply failed")
	}
	return true
}
