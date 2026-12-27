# Conformance

## Reference

- SDK: [ContextVM/sdk](https://github.com/ContextVM/sdk), package `@contextvm/sdk` 0.14.5
- Tag: `v0.14.5`
- Commit: `ae12626c86f93e27aa813feb552eb960aa78830a`
- Local clone: `../contextvm-ts-sdk`

## Rules

1. The TypeScript test suite is the spec: list every case of each named test file as `port`, `skip` (give the reason) or `later` (a CEP not built yet), and mark a ported case `passing` once its `TestConformance<Area>_<Case>` test passes.
2. When our behaviour differs, the TypeScript behaviour wins unless the ContextVM spec says otherwise; record every exception under Notes.

## Table format

Each milestone section below gets a table with these columns.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |

## M1: client transport

## M2: server

## M3: encryption

## M4: discovery

## M5: gateway, proxy, CLI and v0.1.0

## M6: CEP-8 payments
