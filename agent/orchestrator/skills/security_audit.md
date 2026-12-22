---
description: Check Go services for unbounded memory growth, secret leakage, and auth boundary gaps
---
Review code for DoS vectors (unbounded maps/caches, missing TTL eviction), secret leakage in errors or logs, and missing input validation. Report only concrete, reproducible risks with file and line numbers.
