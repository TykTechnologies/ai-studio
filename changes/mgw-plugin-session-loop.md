---
section: fixes
group: Plugins and marketplace
---
- **Microgateway: a plugin unloaded or reloaded right after it was loaded could leave its session loop running**, which logged an error every 5 seconds until the gateway was restarted. The loop now always ends with the plugin.
