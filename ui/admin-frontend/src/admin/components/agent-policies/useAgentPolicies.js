import { useCallback, useEffect, useRef, useState } from "react";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";
import apiClient from "../../utils/apiClient";
import { listAll } from "../../utils/listAll";
import { agentPolicyService } from "../../services/agentPolicyService";

/**
 * All projects as { id, name }. The Community Edition has none: the server
 * answers 402 there.
 */
export const fetchProjects = async () => {
  let res;
  try {
    res = await listAll(apiClient, "/projects");
  } catch (err) {
    if (err.response?.status === 402) return [];
    throw err;
  }
  return (res.data?.data || []).map((p) => ({ id: Number(p.id), name: p.attributes?.name }));
};

/**
 * All projects, once wanted and if the user may read them. Empty while they
 * load and if they cannot be loaded. They are read once, also when wanted
 * changes, as it does each time the list that names them loads again.
 */
export const useProjects = (wanted) => {
  const [projects, setProjects] = useState([]);
  const loaded = useRef(false);
  const { canAnywhere } = usePermissions();
  const needed = canAnywhere(P.PROJECTS_READ) && wanted;
  useEffect(() => {
    if (!needed || loaded.current) return undefined;
    let current = true;
    fetchProjects()
      .then((all) => {
        if (!current) return;
        loaded.current = true;
        setProjects(all);
      })
      .catch(() => {});
    return () => {
      current = false;
    };
  }, [needed]);
  return projects;
};

/**
 * Names of the projects that assignments name. Without them, or without the
 * permission to read projects, their IDs show.
 */
export const useAssignedProjects = (assignments) => useProjects(assignments.some((a) => a.project_id));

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

/** A policy with its versions, newest first, and its assignments. */
export const fetchPolicy = async (id) => {
  const [policy, versions, assignments] = await Promise.all([
    agentPolicyService.get(id),
    agentPolicyService.versions(id),
    agentPolicyService.assignments(id),
  ]);
  return { policy, versions, assignments };
};
