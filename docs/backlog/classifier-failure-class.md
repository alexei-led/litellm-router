---
worth: yes
where: src/service/internal/rating/client.go:188
added: 2026-12-12
---

# Record the classifier failure class without request data

The personal smoke could not distinguish an HTTPS transport error from an HTTP rejection using `classifier.outcome: error`. The route can return `deadline` before the classifier finishes, so that record cannot diagnose a late failure either.

Record a bounded class for DNS, TLS, timeout, missing credential, and other transport failures, plus the numeric status for non-2xx responses. Include late failures. Do not log raw errors, URLs, headers, response bodies, prompts, or credentials. Test each class with synthetic inputs and verify the log excludes those values.
