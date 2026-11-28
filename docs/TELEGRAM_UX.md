# Using LuxmedWatcher

Open the bot in a private Telegram chat. An administrator uses `/start`. An invited user sends `/start CODE` with the code issued by the administrator.

## Connect an account and create a search

1. Open the Mini App with `/app`. In **Settings**, choose **Sign in to LUX MED** and open Chrome. Complete sign-in and any MFA on the LUX MED page, then close the viewer. The browser keeps the session for background checks.
2. Create a search in the Mini App or send `/new`. Pick a city and a service. Add dates, hours, a doctor or clinics if you want to narrow the results.
3. Watch for a Telegram message when matching slots appear. Open **Found** in the Mini App to browse by day. Telegram clients that cannot display an HTML widget receive the text card and inline actions.

<img src="images/telegram-card.png" alt="Telegram slot card with three Book buttons and fictional appointment data" width="390">

If the portal asks you to sign in again, use **Settings** or `/connect`. You can opt into encrypted saved login. Switching to Chrome removes that saved login from the active database while keeping the searches.

## Book and get reminders

Tap **Book** on a Telegram card or select a time and tap **Confirm booking** in the Mini App. Follow the status shown. LUX MED can confirm a visit, say the slot has been taken, or require an extra step in its portal. If the result is uncertain, check your appointments in the portal before trying again. Some bookings need a referral, questionnaire or payment.

A confirmed visit appears in **Found** and has a reminder switch. Turning it on schedules Telegram reminders 24 hours and 2 hours before the appointment, when those times are still in the future. Appointment times are shown in the Europe/Warsaw time zone.

Enable **Auto-booking** when creating or editing a search. The watcher tries matching slots in order. A provider-confirmed automatic booking pauses that search and enables reminders. You can change the setting from the saved search.

## Commands

| Command | Action |
| --- | --- |
| `/start` | Open the bot menu |
| `/app` | Open the Mini App if configured |
| `/connect` | Connect LUX MED or choose a sign-in method |
| `/new` | Create a search |
| `/watches` | Review, pause or check searches |
| `/history` | Open found slots |
| `/book` | Open the patient portal |
| `/logout_luxmed` | Disconnect and pause active searches |
| `/invite [max_uses]` | Create an invite as an administrator |
