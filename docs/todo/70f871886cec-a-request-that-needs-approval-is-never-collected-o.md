---
id: 70f871886cec
kind: bug
title: A request that needs approval is never collected on a machine attached to a satellite
seq: 2783
status: todo
priority: p0
labels:
    - satellite
    - approval
reporter: claude-44adbcd5
created: 2026-12-24T23:46:08.564682Z
---

Seen in the live check on 2026-12-24 (outpost v1.0.0-rc.60): a harmless request that needs the owner's approval, sent through the assistant to a machine attached to a satellite, stayed queued. It never reached approval, nothing ran, and nobody was told. Plain live tasks to the same machine work.

Cause (read in the code): internal/agent/requestwait pauses while SatelliteAttached is true (b1380a8, 2026-12-14), and the other pick-up, the weave-conduct service, is off by default. With both off nothing collects the request. Older than rc.60: rc.59 has the same pause.

Also seen: a machine on rc.47 does not answer the live route although its satellite lists it online; its echo stayed queued. Check whether that is the same gap.

Wanted:
1. A request for a machine on a satellite is collected with default settings, shown for approval and run exactly once, also when both pick-ups are on.
2. Until it is collected the sender is told that it waits, why, and what fixes it; no silent queue.
3. A test with one hub, one satellite and one attached machine with default settings: refused, approved once, sent twice with the same key. The existing tests passed because they did not cover this setup.

Added after the live check: a cancel is queued for the same machine that does not collect, so a waiting request cannot be cancelled either. Wanted:

4. Cancelling a request that no machine has collected takes effect on the hub at once, and it can never run afterwards. (The hub half is hosted work; the outpost must refuse a request cancelled before it was collected.)

State 2026-12-24: fixed in private commits, not pushed, not released; it ships with the next release the owner calls. Left: rebase on current heads and bump the yoke pin; run the four end-to-end scenarios again (the last two changes, one bad request blocks no other and old claims expire, have package tests only); release the hub first, then outpost and bashy; then check that the two live test requests never ran. Follow-ups: 81981f45e4a7, 92320f91b94c.
