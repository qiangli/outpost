---
id: 92320f91b94c
kind: bug
title: While a request runs, the outpost collects no other request, a cancel included
seq: 2785
status: todo
priority: p2
labels:
    - approval
created: 2026-12-25T00:36:41.008211Z
---

Read in the code, not yet shown by a test. One drain waits until every request it started has ended (waitGatewayBatch in yoke pkg/weave), and the request waiter waits for the drain. So a cancel for a long running command is fetched only after the command ended, and other requests queue behind it. A request that waits for approval does not block.

Wanted: a cancel reaches a running command. First step: a red test with a long command and a cancel sent meanwhile. Found while fixing 70f871886cec.
