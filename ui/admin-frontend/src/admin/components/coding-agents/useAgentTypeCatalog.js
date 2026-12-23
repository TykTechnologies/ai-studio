import { useEffect, useState } from "react";
import { agentTypeService } from "../../services/agentTypeService";
import { P } from "../../rbac/permissions";
import { usePermissions } from "../../context/PermissionsContext";

/** The agent type catalog, for the names of types; empty without permission. */
const useAgentTypeCatalog = () => {
  const canRead = usePermissions().can(P.AGENT_TYPES_READ);
  const [catalog, setCatalog] = useState([]);
  useEffect(() => {
    if (!canRead) return;
    agentTypeService
      .list()
      .then(({ data }) => setCatalog(data))
      .catch(() => setCatalog([]));
  }, [canRead]);
  return catalog;
};

export default useAgentTypeCatalog;
