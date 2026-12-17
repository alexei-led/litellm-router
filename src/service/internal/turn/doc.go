// Package turn derives contract §6 turn facts from an incoming protocol.TurnView.
// It chooses no route, performs no I/O, and reads no state or clock.
//
// Classify skips trailing system messages, like the native router
// (claude-model-router lib/facts.mjs:20-22). Unlike the native router, it
// requires only tool results and harness text for a continuation.
// Harness detection checks configured prefixes literally, without trimming.
// The native router removes complete reminder spans anywhere and trims the
// joined text (lib/facts.mjs:146-154); it has no equivalent prefix test.
// SpawnAsk takes the final user's text parts in order, unlike the native
// router, which uses separate spawn event text (hooks/native-router.mjs:3057-3074).
// Classifier masking and clipping are separate from spawn text extraction.
//
// Lineage hashes the compact JSON array of canonical messages before the
// message at count-1 (AD-56; contract §6 and §7.3). Thinking placeholders
// retain only their type. The adapter strips thinking from the forwarded
// body, not from the incoming projection used to compute this hash.
//
// Failure detection uses the native router's diagnostic normalization,
// UTF-16 FNV-1a, 40-message lookback, and call ordering (lib/facts.mjs:30-49,
// 75-94,123-154). It sees only the adapter's joined, 8000-code-point-clipped
// result text (§5.1), not the full diagnostic or its original block boundaries.
// Only tool calls with act code or docs count as edits (AD-57). Unlike the
// native router (lib/facts.mjs:69-73), Bash writes do not count: the projection
// has no command, and writes and reruns both use act ops.
package turn
