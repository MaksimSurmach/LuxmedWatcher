package bot

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
)

func TestRatingsInNotificationAndTextFallback(t *testing.T) {
	ctx := t.Context()
	sent := make(chan string, 8)
	b := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendWidget") {
			sent <- r.FormValue("html")
			sent <- r.FormValue("caption")
			w.WriteHeader(400)
			fmt.Fprint(w, `{"ok":false,"error_code":400}`)
			return
		}
		sent <- r.FormValue("text")
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":19}}`)
	})
	b.cfg.Ratings = ratings.New(ctx, b.db)
	u := createUser(t, b, 101, domain.UserStatusActive)
	if err := b.db.SaveDoctorProfile(ctx, "ZnanyLekarz", "anna-zuk", `{"Name":"anna żuk","City":"łódź","Specialty":"kardiolog","Score":4.8,"Reviews":57}`, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	items := []domain.AppointmentHistory{slot("Łódź", "A & B", "Main", "Anna Żuk", 5, 9, 30)}
	watch := domain.Watch{UserID: u.ID, DoctorMode: domain.DoctorModeAny}
	for _, action := range []string{"ratings:on", "znany:off"} {
		b.handleAction(ctx, u.TelegramUserID, action, nil)
		<-sent
		user, err := b.db.UserByID(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := b.NotifyAppointments(ctx, user, watch, items, 1); err != nil || id != 19 {
			t.Fatalf("id=%d err=%v", id, err)
		}
		for _, part := range []string{"widget", "caption", "fallback"} {
			msg := <-sent
			want := action == "ratings:on"
			if strings.Contains(msg, "https://www.znanylekarz.pl/profil/anna-zuk") != want || strings.Contains(msg, "4.8") != want || strings.Contains(msg, "(57)") != want {
				t.Errorf("%s %s: %s", action, part, msg)
			}
		}
		if items[0].Rating != nil {
			t.Fatal("modified shared history")
		}
	}
}
