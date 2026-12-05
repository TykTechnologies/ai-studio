---
section: fixes
group: Edges and control plane
---
- **Disabling or deleting a user stops their Apps' keys on Microgateways at once** (TAS-51). The keys were deactivated in AI Studio, but connected Microgateways were not told, so they kept accepting them until their credential cache expired (up to 5 minutes) or the next configuration sync. AI Studio now announces each deactivated key after the change commits, as it does when an App's key is deactivated, so connected Microgateways refuse it within about a second.
