---
id: 81981f45e4a7
kind: bug
title: An approval that is open while the outpost restarts is cancelled as unanswered
seq: 2784
status: todo
priority: p1
labels:
    - approval
created: 2026-12-25T00:36:40.811241Z
---

A request waits for approval, then the outpost restarts (an update does this too). On the way down the wait ends and is recorded as a denial, so the sender reads 'cancelled: approval-unanswered' at once, though nobody was asked for the full 10 minutes. A yes that comes later runs nothing.

Safe today: it never runs twice and never without the yes (end-to-end scenario approval-pickup, step restart: state cancelled, 0 runs).

Wanted: the request survives the restart, or the reason says that the machine restarted and to send it again. Cause: awaitApproval in yoke pkg/weave treats the end of its context like an unanswered wait (ask.DenyUnanswered). Found while fixing 70f871886cec.
