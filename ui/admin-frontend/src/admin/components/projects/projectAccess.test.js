import { projectAccess } from './projectAccess';
import { P } from '../../rbac/permissions';

const project = { id: '5', attributes: { workspace_id: 2 } };
const holds = (...perms) => (ws, perm) => ws === 2 && perms.includes(perm);

describe('projectAccess', () => {
  it('gives an administrator every control', () => {
    const a = projectAccess(project, holds(P.PROJECTS_WRITE));
    expect(a).toMatchObject({ admin: true, canManageMembers: true, canAllocate: true, canEditBudget: true });
  });

  it('gives a Lead members, invites and allocations but not the ceiling', () => {
    const a = projectAccess(project, holds(), 'lead');
    expect(a).toMatchObject({ admin: false, canManageMembers: true, canAllocate: true, canEditBudget: false });
  });

  it('gives a Coordinator members and invites only', () => {
    const a = projectAccess(project, holds(), 'coordinator');
    expect(a).toMatchObject({ admin: false, canManageMembers: true, canAllocate: false, canEditBudget: false });
  });

  it('leaves a reader read-only', () => {
    const a = projectAccess(project, holds(P.PROJECTS_READ));
    expect(a).toMatchObject({ canManageMembers: false, canAllocate: false, canEditBudget: false });
  });
});
