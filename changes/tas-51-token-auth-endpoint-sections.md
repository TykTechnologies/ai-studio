---
section: new
group: Console and management API
---
### Token authentication on tools, data sources, routers and plugin endpoints (Enterprise)

The Token authentication section of the LLM editor (TAS-51) is now also in the editors and detail pages of tools, data sources, model routers, semantic routers, and plugins with custom endpoints. It works the same way as on LLMs:
- choose the accepted issuers, and whether App keys still work alongside tokens
- the setting is saved right after the object
- editing needs write on that object type in its Workspace; other users see it read-only
- the detail pages show a read-only summary

A plugin's token authentication is set when the plugin is edited, once its custom endpoints are known.
