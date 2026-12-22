---
description: Audit Go code for data races, mutex scope across I/O, and context cancellation leaks
---
Inspect Go concurrency primitives carefully. Check for unsynchronized field access under go test -race, locks held across blocking callbacks or network I/O, and shared in-flight loads that fail other waiters when one caller cancels its context.
