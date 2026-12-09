# Artemis

Server–Client 模式的代码 Agent：常驻 Server（agent-runtime、工作区、会话）+ MyGo 桌面/移动客户端 + 中继。

## Agent skills

### Issue tracker

GitHub Issues in `ijkzen/artemis` (private), managed with the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

Default five roles: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` + `docs/adr/` at the repo root. See `docs/agents/domain.md`.

### UI/UX

Any client UI change must follow the repository's only design guidance source, `DESIGN.md`: read it before editing `internal/ui` or `internal/mobileui`, and run its review checklist (with screenshots) before submitting.
