---
section: upgrade
group: Schema
---
- **Schema version 60 adds `allow_any_audience`** to token issuers (default false; issuers without an audience get true at start) (TAS-94). The change is additive: older builds can still read the database (`MinReaderSchemaVersion` is unchanged), and they keep accepting any audience from an issuer without one.
