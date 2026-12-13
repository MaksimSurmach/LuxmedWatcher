@AGENTS.md

# Claude Code workflow

The shared instructions above define the module map, OOP and GRASP rules, safety
invariants and checks. Read [the integration guide](docs/CORE.md) before changing
an interface. Follow a user action from the adapter through the engine to the
transaction and back to the view.

- Keep adapter work inside the assigned worktree. Agree with the core owner on
  request types, identity, version checks, errors and cancellation before coding.
- Use small focused subagents when requested. Give each a list of owned files,
  the destination branch, expected tests and explicit integration points.
- Put new use cases in `internal/core` and expose safe client operations via
  `watcher`. Keep provider code in adapters and scope every receipt to its
  recipient. Test pairing, concurrent clients and revocation when changing
  identity or notification behavior.
- Review subagent diffs and tests yourself. Check the browser and gateway against
  the same profile key. Verify both web-only and Telegram paths on auth changes.
- For doctor ratings follow [the shared contract](docs/CORE.md#doctor-ratings).
  Verify opt-out during a lookup, a namesake, an unrated slot and a linked
  client. Keep provider HTTP and parsing in `adapters/znanylekarz`.
- Report remaining integration work and any skipped checks. Never mark a task
  done just because a background agent launched or a script returned zero.
- For a component PR, push only the assigned branch. Merge into the agreed
  integration branch after review. Re-run checks on the combined tree.
