import { useCallback, useEffect, useRef, useState } from "react";
import apiClient from "../../utils/apiClient";
import { agentPolicyService } from "../../services/agentPolicyService";

/** Names of the projects that assignments name; without them, their IDs show. */
export const useAssignedProjects = (assignments) => {
  const [projects, setProjects] = useState([]);
  const needed = assignments.some((a) => a.project_id);
  useEffect(() => {
    if (!needed) return undefined;
    let current = true;
    apiClient
      .get("/projects", { params: { page_size: 100 } })
      .then((res) => current && setProjects((res.data?.data || []).map((p) => ({ id: Number(p.id), name: p.attributes?.name }))))
      .catch(() => {});
    return () => {
      current = false;
    };
  }, [needed]);
  return projects;
};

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

/** A policy with its versions, newest first, and all assignments. */
export const fetchPolicy = async (id) => {
  const [policy, versions, assignments] = await Promise.all([
    agentPolicyService.get(id),
    agentPolicyService.versions(id),
    agentPolicyService.assignments(),
  ]);
  return { policy, versions, assignments };
};
