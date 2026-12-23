import React, { useEffect, useState } from "react";
import { Chip, MenuItem, TextField } from "@mui/material";
import { useIsEnterprise } from "../../context/EditionContext";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";
import { listProjects } from "../../services/projectsService";
import { agentTypeName } from "../coding-agents/format";
import useAgentTypeCatalog from "../coding-agents/useAgentTypeCatalog";

// A select of the options, or a chip for an id from a link that is not among
// them (no permission to list them, or since deleted).
const IdFilter = ({ name, value, options, onChange }) => {
  const known = options.some((o) => o.id === value);
  return (
    <>
      {options.length > 0 && (
        <TextField select size="small" label={name} value={known ? value : ""} onChange={(e) => onChange(e.target.value)} sx={{ minWidth: 150 }}>
          <MenuItem value="">All</MenuItem>
          {options.map((o) => (
            <MenuItem key={o.id} value={o.id}>
              {o.name}
            </MenuItem>
          ))}
        </TextField>
      )}
      {value && !known && <Chip label={`${name} ${value}`} onDelete={() => onChange("")} />}
    </>
  );
};

/**
 * The anomaly list's filters by project and agent type. Each is offered only
 * to those who may list what it chooses from; projects are Enterprise.
 */
const ContributorFilters = ({ filters, onChange }) => {
  const canReadProjects = usePermissions().can(P.PROJECTS_READ);
  const listed = useIsEnterprise() && canReadProjects;
  const [projects, setProjects] = useState([]);
  const catalog = useAgentTypeCatalog();

  useEffect(() => {
    let live = true;
    setProjects([]);
    if (listed) {
      listProjects({ page_size: 500 })
        .then(({ data }) => live && setProjects(data.map((p) => ({ id: String(p.id), name: p.attributes?.name || `#${p.id}` }))))
        .catch(() => {});
    }
    return () => {
      live = false;
    };
  }, [listed]);

  const agentTypes = catalog.map(({ id }) => ({ id, name: agentTypeName(id, catalog) }));
  return (
    <>
      <IdFilter name="Project" value={filters.projectId} options={projects} onChange={(projectId) => onChange({ projectId })} />
      <IdFilter name="Agent type" value={filters.agentTypeId} options={agentTypes} onChange={(agentTypeId) => onChange({ agentTypeId })} />
    </>
  );
};

export default ContributorFilters;
