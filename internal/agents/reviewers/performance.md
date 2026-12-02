---
area: performance and efficiency
---
N+1 queries and database or network calls inside loops, unbounded queries or result sets that load everything into memory, missing indexes on columns that are filtered, joined or sorted, O(n^2) or worse on a hot path, repeated work that could be hoisted out of a loop or cached, allocations and copies in tight loops, resource leaks (connections, file handles, goroutines or timers left running), blocking or synchronous calls on a latency-sensitive path, and chatty round-trips to a database or service that could be batched.
