import { useCallback, useEffect, useRef, useState } from "react";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";
import apiClient from "../../utils/apiClient";
import { listAll } from "../../utils/listAll";
import { agentPolicyService } from "../../services/agentPolicyService";

// All objects of path as { id, name }. The Community Edition may have none: the
// server answers 402 there.
const fetchNames = async (path) => {
  let res;
  try {
    res = await listAll(apiClient, path);
  } catch (err) {
    if (err.response?.status === 402) return [];
    throw err;
  }
  return (res.data?.data || []).map((o) => ({ id: Number(o.id), name: o.attributes?.name }));
};
export const fetchProjects = () => fetchNames("/projects");
export const fetchTeams = () => fetchNames("/groups");

/**
 * What fetch returns, once wanted and if the user has permission. Empty while
 * it loads and if it cannot be loaded. It is read once, also when wanted
 * changes, as it does each time the list that names the objects loads again.
 */
const useNames = (fetch, permission, wanted) => {
  const [names, setNames] = useState([]);
  const loaded = useRef(false);
  const { canAnywhere } = usePermissions();
  const needed = canAnywhere(permission) && wanted;
  useEffect(() => {
    if (!needed || loaded.current) return undefined;
    let current = true;
    fetch()
      .then((all) => {
        if (!current) return;
        loaded.current = true;
        setNames(all);
      })
      .catch(() => {});
    return () => {
      current = false;
    };
  }, [fetch, needed]);
  return names;
};
export const useProjects = (wanted) => useNames(fetchProjects, P.PROJECTS_READ, wanted);

/**
 * Names of the projects and teams that assignments name. Without them, or
 * without the permission to read them, their IDs show.
 */
export const useAssignedProjects = (assignments) => useProjects(assignments.some((a) => a.project_id));
export const useTeams = (wanted) => useNames(fetchTeams, P.GROUPS_READ, wanted);
export const useAssignedTeams = (assignments) => useTeams(assignments.some((a) => a.group_id));

/**
 * What fetch returns, with { data, error, reload }. An answer that a newer
 * request has overtaken is dropped.
 */
export const useLoaded = (fetch) => {
  const [state, setState] = useState({ data: null, error: null });
  const seq = useRef(0);
  const reload = useCallback(async () => {
    seq.current += 1;
    const mine = seq.current;
    try {
      const data = await fetch();
      if (mine === seq.current) setState({ data, error: null });
    } catch (error) {
      if (mine === seq.current) setState((old) => ({ ...old, error }));
    }
  }, [fetch]);
  useEffect(() => {
    setState({ data: null, error: null });
    reload();
    return () => {
      seq.current += 1;
    };
  }, [reload]);
  return { ...state, reload };
};

/**
 * A policy with its versions, newest first, its assignments, and the rollout
 * that is active, if any.
 */
export const fetchPolicy = async (id) => {
  const [policy, versions, assignments, rollouts] = await Promise.all([
    agentPolicyService.get(id),
    agentPolicyService.versions(id),
    agentPolicyService.assignments(id),
    agentPolicyService.rollouts(id),
  ]);
  return { policy, versions, assignments, rollout: rollouts.find((r) => r.state === "active") };
};
