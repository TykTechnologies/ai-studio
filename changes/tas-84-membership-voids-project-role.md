---
section: security
group: Console and management API
---
- **A suspended or removed project membership ends the user's project role** (Enterprise). Before, a Project Lead or Coordinator whose membership of the project was suspended or removed could still read and manage the project through the admin project routes, list it, and export its reports. Now the role counts only while the membership is active. This applies everywhere a project role is read: the admin project routes, the project list and exports, the effective permissions view, the budget alerts and declined-invite notices sent to its Leads and Coordinators, the portal's project pages (no role and no budget figures), and the portal's **Agents** page. A role assigned to a user who has no membership row of the project keeps working. Reinstating the membership brings the role back.
