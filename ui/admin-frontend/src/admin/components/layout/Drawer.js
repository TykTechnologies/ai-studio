import React, { useCallback, useMemo } from 'react';
import BaseDrawer from './base-drawer';
import useNavManifest, { toMenuItems } from '../../hooks/useNavManifest';
import { usePermissions } from '../../context/PermissionsContext';
import { P, toArray } from '../../rbac/permissions';
import { useMyProjectRoles } from '../projects/projectAccess';

// Whether any menu item (at any depth) asks for the permission.
const menuHasPermission = (items, perm) =>
  items.some((item) => toArray(item.permission).includes(perm) || menuHasPermission(item.subItems || [], perm));

/**
 * The admin menu, from the navigation manifest (GET /common/nav): which
 * groups exist, their order, feature gates and plugin sections are decided
 * in api/nav.go, filtered by the user's permissions.
 */
const Drawer = () => {
  const { canAny, canAnywhere } = usePermissions();
  const { manifest, loading } = useNavManifest();

  // The server has already filtered the menu; this hides an entry at once
  // when a permission is revoked, before the reload lands. Like the route
  // guard (RequirePermission) and the server's filter, a permission on a
  // Workspace resource counts when held in any Workspace (.57); Workspace
  // roles never carry global permissions, so for those this is the global
  // check. canAnywhere may be absent where tests mock usePermissions.
  const holds = useCallback(
    (perm) => (canAnywhere ? canAnywhere(perm) : canAny([perm])),
    [canAny, canAnywhere]
  );

  const menuItems = useMemo(() => toMenuItems(manifest?.admin || []), [manifest]);

  // A Project Lead or Coordinator sees Projects without projects read (the
  // server lists it for them, api/nav.go). Their roles are loaded only when
  // the menu has such an entry the permissions alone would hide.
  const needsProjectRoles = useMemo(
    () => !holds(P.PROJECTS_READ) && menuHasPermission(menuItems, P.PROJECTS_READ),
    [holds, menuItems]
  );
  const { roles: projectRoles } = useMyProjectRoles(needsProjectRoles);
  const hasProjectRole = projectRoles.size > 0;

  const isItemAllowed = useCallback(
    (item) =>
      !item.permission ||
      toArray(item.permission).some((perm) => holds(perm) || (perm === P.PROJECTS_READ && hasProjectRole)),
    [holds, hasProjectRole]
  );

  if (loading) {
    return null;
  }

  return (
    <BaseDrawer
      id="admin"
      menuItems={menuItems}
      isCollapsible={true}
      isItemAllowed={isItemAllowed}
    />
  );
};

export default Drawer;
