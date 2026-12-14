---
name: Luxmed Watcher
description: A personal appointment schedule for desktop, mobile browsers and Telegram.
colors:
  background: "#f3faf9"
  surface: "#ffffff"
  border: "#dceae9"
  text: "#14384a"
  muted: "#506c7a"
  action: "#007b73"
  accent: "#006e69"
  selected: "#def6ef"
  day: "#e8f8f4"
  time: "#dcf7ee"
  time-ink: "#00635d"
  warning: "#934407"
typography:
  headline:
    fontFamily: "system-ui, -apple-system, Segoe UI, Roboto, sans-serif"
    fontSize: "31px"
    fontWeight: 700
  body:
    fontFamily: "system-ui, -apple-system, Segoe UI, Roboto, sans-serif"
    fontSize: "16px"
    fontWeight: 400
---

# Mint Schedule

[Approved screens and acceptance cases](docs/plans/mint-schedule.md) · [Product scope](PRODUCT.md)

## Reading order

1. Show connection state, city when shared by all searches, unique available times and update time.
2. Keep the saved search and its last successful check beside the results. Counts can overlap.
3. Filter within one search. Show the matched totals before the first day. Keep a single date picker.
4. Use Warsaw calendar days. Within a day group times under a doctor and street. Distinguish different addresses at one facility. Time buttons have tabular figures and an accessible name including the appointment details.
5. Confirm the exact time before booking. Keep visits and reminders separate from availability. Keep automatic booking behind explicit consent.

## Surfaces

| Surface | Layout |
| --- | --- |
| Desktop | Surface-colored header, 1270px maximum width, 287px search list, 22px gap. Reduce the list to 238px at 1150px. |
| Compact web | Replace the list with a service selector at 930px. At 760px use a 2 × 2 filter grid, times below the provider and bottom navigation. |
| Telegram | Use the compact schedule with a shorter header, safe insets, three destinations and native Back handling. |
| Remote sign-in | Keep the viewer at `/` visually separate. Warm paper, white cards and navy actions. Preserve canvas focus, zoom and connection states. |

## Interaction and typography

Use system fonts, 31/25px page headings, 21/18px search headings, 16px times and 13–14px secondary labels.
Use 16/13px panel radii, 10px control radii and at least 44px touch targets. Wrap long names and addresses.
The device theme picker applies immediately. Auto follows Telegram in the Mini App and the system in a browser. Keep the sign-in viewer in the same mode with its own palette.
Dark Mint uses a #0d1b20 background, #14282e surfaces, #d5e9e6 text and #5bdbc7 actions. Time buttons use #a1f4df text on #194741.
Pair each state with text and a symbol. Keep keyboard focus visible, restore it after dialogs, and leave the final action clear of fixed navigation.
Refresh quietly. Preserve the user's selection and do not move a booking target under the pointer. Mark old results when disconnected and prevent booking until a fresh response arrives.
