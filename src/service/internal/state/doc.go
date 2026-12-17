// Package state holds the §7 scope record and the four scripts of
// docs/contract.md §7.3: begin, commit, rate and settle.
//
// The scripts are pure transition functions over the record (AD-52). A store
// supplies the stored record and the clock from one consistent read, calls the
// function, and persists the returned record only when the transition bumped
// Ver. On a concurrent change the store re-reads and re-applies, at most three
// times, then returns ErrUnavailable. A contract conflict (commit after another
// writer changed Ver since begin) is a CommitResult, not an error.
//
// Because Ver is the write signal, a transition that changes nothing leaves Ver
// untouched and the store must not write or refresh the scope TTL. Every
// transition that changes the record increments Ver exactly once. A commit
// within the request deadline cannot see a version reused after TTL expiry:
// begin refreshed the scope TTL, which exceeds the request deadline. A store's
// own read-to-write window can still straddle an expiry and see the scope
// recreated at the same Ver, so a store must fence recreation: the Redis store
// also compares the key's absolute expiry (PEXPIRETIME); the memory store reads
// and writes under one lock (board AD-58).
//
// Record is contract.ScopeSnapshot: the §7.2 field names and wire shapes are
// defined in row 1.1 and are not repeated here.
//
// Auto keeps independent guards for raw demand, selected-route acceptance,
// and shared physical observations. State takes selection and accepted advice
// as inputs; neither store reads the catalog or runs policy.
// Serving-engine switches are inferred from the record: detected switches
// fence old pending outcomes and ratings, while in-flight work before the
// first committed decision cannot initialize Auto on settlement (AD-66).
package state
