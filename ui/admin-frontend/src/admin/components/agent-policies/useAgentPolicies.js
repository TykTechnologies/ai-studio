import { useCallback, useEffect, useRef, useState } from "react";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";
import apiClient from "../../utils/apiClient";
import { listAll } from "../../utils/listAll";
import { agentPolicyService } from "../../services/agentPolicyService";

/** All projects as { id, name }, once wanted and if the user may read them. */
export const useProjects = (wanted) => {
  const [projects, setProjects] = useState([]);
  const { canAnywhere } = usePermissions();
  const needed = canAnywhere(P.PROJECTS_READ) && wanted;
  useEffect(() => {
    if (!needed) return undefined;
    let current = true;
    listAll(apiClient, "/projects")
      .then((res) => current && setProjects((res.data?.data || []).map((p) => ({ id: Number(p.id), name: p.attributes?.name }))))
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
