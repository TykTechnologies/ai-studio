---
section: upgrade
group: Schema
---
- **Schema version 61 adds `allow_any_audience`** to token issuers (default false; issuers without an audience get true at start) (TAS-94). The change is additive: builds at schema version 60 can still read the database (`MinReaderSchemaVersion` stays 60), and they keep accepting any audience from an issuer without one.
