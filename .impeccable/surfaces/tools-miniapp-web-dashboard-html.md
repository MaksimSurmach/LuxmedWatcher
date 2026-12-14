---
version: 1
slug: "tools-miniapp-web-dashboard-html"
primary_target: "tools/miniapp/web/dashboard.html"
related_targets: ["tools/miniapp/web/index.html"]
---

# Personal schedule and sign-in

[Mint Schedule, variant 2](../../docs/plans/mint-schedule.md) was approved on 2026-12-13.
Use its desktop, mobile web and Telegram views as visual references and
[DESIGN.md](../../DESIGN.md) for the shared controls. The viewer at `/` retains its sign-in design.

- Start with one saved search, its last successful check and the nearest available times.
- Preserve direct entry from old and new Telegram buttons. Only show a linked time after server verification.
- Make doctor, facility, time window and date temporary filters. The search editor changes persisted conditions.
- Keep a clear distinction between no results, paused, incomplete data, sign-in required and offline.
- Test long labels in Polish, English, Russian, Ukrainian and Belarusian, both themes, keyboard and touch.
- Use the existing Go gateway, native controls and ES modules. No third-party assets in the dashboard.
