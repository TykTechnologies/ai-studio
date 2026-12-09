import React, { useEffect, useMemo, useState } from 'react';
import BaseDrawer from './base-drawer';
import useNavManifest, { toMenuItems } from '../../hooks/useNavManifest';
import pubClient from '../../utils/pubClient';
import { PROJECT_INVITES_CHANGED } from '../../../portal/services/projectsPortalService';

// usePendingInvites counts the user's pending project invites for the
// Projects badge, when the menu has Projects (Enterprise). It reloads when
// an invite is joined or declined.
const usePendingInvites = (enabled) => {
  const [count, setCount] = useState(0);
  useEffect(() => {
    if (!enabled) {
      setCount(0);
      return undefined;
    }
    let live = true;
    const load = async () => {
      try {
        const response = await pubClient.get('/common/project-invites');
        if (live) setCount((response.data?.data || []).length);
      } catch {
        if (live) setCount(0);
      }
    };
    load();
    window.addEventListener(PROJECT_INVITES_CHANGED, load);
    return () => {
      live = false;
      window.removeEventListener(PROJECT_INVITES_CHANGED, load);
    };
  }, [enabled]);
  return count;
};

/**
 * Portal navigation, from the navigation manifest (GET /common/nav,
 * api/nav.go portalNav). "Browse" is the one place to find something to
 * build with (UX review D4): the unified catalog, then one entry per asset
 * type and per plugin resource type, each a filtered view of the same
 * catalog. Which catalog holds an asset is a filter inside those pages, not
 * a level of navigation. Portal plugin sections follow.
 */
const PortalDrawer = ({ open }) => {
  const { manifest, loading } = useNavManifest();
  const portal = manifest?.portal;
  const hasProjects = (portal || []).some((item) => item.id === 'projects');
  const pendingInvites = usePendingInvites(hasProjects);
  const menuItems = useMemo(
    () =>
      toMenuItems(
        (portal || []).map((item) => (item.id === 'projects' ? { ...item, badge: pendingInvites } : item))
      ),
    [portal, pendingInvites]
  );

  if (loading) {
    return null;
  }

  return (
    <BaseDrawer
      id="portal"
      menuItems={menuItems}
      showToolbar={false}
      customStyles={{
        marginTop: 'var(--studio-header-height)'
      }}
      defaultOpen={open !== false}
      defaultExpandedItems={{
        'browse': true,
      }}
    />
  );
};

export default PortalDrawer;
