---
worth: yes
added: 2026-12-13
---
# Verify ordinary rewrites against the serving router

A non-null `user_config` can select a request-specific LiteLLM router (`v1.109.0:litellm/proxy/route_llm_request.py:93–107,842–843`). The ordinary adapter rewrite resolves candidate deployment, access and stream capability against the global router; recovery already rejects request-specific shaping. Decide whether ordinary rewrites should reject unverified dispatch or verify the alternate router. Test with synthetic route configuration and compare the actual serving deployment on both pins. Found in review of PR #155; not tested against a production configuration.
