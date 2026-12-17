---
worth: yes
where: src/service/cmd/router/redis_test.go:70
added: 2026-12-13
---

# Run Redis TLS and cluster integration tests in CI

The go job provides only standalone Redis. The TLS/ACL and three-primary cluster tests skip without their fixture environment variables. Provide isolated fixtures and run both tests in CI; validate certificate rejection, ACL restrictions, cluster slot routing, and teardown without touching shared volumes. Deferred from test cleanup wave A (#166): it exceeded the one-CI-service cap.
