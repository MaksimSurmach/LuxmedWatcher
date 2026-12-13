package bot

import (
	"context"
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
	b.cfg.Ratings = ratings.New(ctx, b.testDB(), nil)
	u := createUser(t, b, 101, domain.UserStatusActive)
	if err := b.testDB().SaveDoctorProfile(ctx, "ZnanyLekarz", "anna-zuk", `{"Name":"anna żuk","City":"łódź","Specialty":"kardiolog","Score":4.8,"Reviews":57}`, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	items := []domain.AppointmentHistory{slot("Łódź", "A & B", "Main", "Anna Żuk", 5, 9, 30)}
	items[0].ServiceName = "Konsultacja kardiologa"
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

func TestNotificationSkipsRatingsNearDeadlineAndOnMiss(t *testing.T) {
	ctx := t.Context()
	sent := make(chan string, 2)
	b := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sent <- r.PostForm.Encode()
		if strings.HasSuffix(r.URL.Path, "/sendWidget") {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"ok":false,"error_code":400}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":19}}`)
	})
	b.cfg.Ratings = ratings.New(ctx, b.testDB(), nil)
	u := createUser(t, b, 101, domain.UserStatusActive)
	items := []domain.AppointmentHistory{slot("Łódź", "Clinic", "Main", "Anna Żuk", 5, 9, 30)}
	items[0].ServiceName = "Konsultacja kardiologa"
	deliver := func(ctx context.Context, on bool) [2]string {
		t.Helper()
		u.Ratings = domain.RatingSettings{Enabled: on, ZnanyLekarz: true}
		id, err := b.NotifyAppointments(ctx, u, domain.Watch{UserID: u.ID, DoctorMode: domain.DoctorModeAny}, items, 1)
		if err != nil || id != 19 || len(sent) != 2 {
			t.Fatalf("id=%d err=%v requests=%d", id, err, len(sent))
		}
		return [2]string{<-sent, <-sent}
	}
	control := deliver(ctx, false)
	cache := func(profile string) {
		if err := b.testDB().SaveDoctorProfile(ctx, "ZnanyLekarz", "anna-zuk", profile, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	cache(`{"Name":"anna żuk","City":"łódź","Specialty":"kardiolog","Score":4.8,"Reviews":57}`)
	short, cancel := context.WithTimeout(ctx, 6500*time.Millisecond)
	defer cancel()
	if deliver(short, true) != control {
		t.Fatal("urgent delivery should skip the lookup entirely")
	}
	cache("{}")
	if deliver(ctx, true) != control {
		t.Fatal("a missing profile changed the Telegram payload")
	}
}
