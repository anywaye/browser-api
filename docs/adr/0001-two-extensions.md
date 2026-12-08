# ADR 0001 — two extensions, one protocol

Date: 2026-12-08

## Decision

Keep OpenCode Browse's store extension and browser-api's unpacked extension as
separate MV3 extensions. Share the protocol design and primitives (tabs, eval,
wait_for, snapshot, input, screenshot, console, network), not the extension
binary.

## Why

Browsers expose MV3 extensions as isolated worlds with their own pairing keys,
permissions and Web Store update channels. Merging them would mean forking a
store-distributed extension, taking on its release cadence and asking users to
sideload an unpacked build. Two extensions can coexist in one Chrome profile;
clients are separated by `client` namespaces at the relay, so no tab or event
stream is shared accidentally.

## Consequences

- No single "one extension to rule them all" story; users install what they use.
- Protocol changes need version negotiation (`/version`, hello capabilities),
  which browser-api now implements.
- A future merged extension remains possible: the protocol is the contract,
  the extension is replaceable.

