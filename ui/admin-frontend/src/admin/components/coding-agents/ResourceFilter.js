import React, { useEffect, useState } from "react";
import { Autocomplete, TextField } from "@mui/material";
import { useDebounce } from "use-debounce";
import apiClient from "../../utils/apiClient";

const option = (r) => ({ id: String(r.id), name: r.attributes?.name || r.attributes?.email || `#${r.id}` });

/**
 * A filter by one App, project, team or user, searched by name on the server,
 * so that it also works with thousands of them. value is an id, "" for all and
 * "0" for none, which none names. path is that of the list.
 */
const ResourceFilter = ({ label, path, none, value, onChange }) => {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [search] = useDebounce(text.trim(), 300);
  const [found, setFound] = useState([]);
  const [chosen, setChosen] = useState(null);
  const noOne = none ? { id: "0", name: none } : null;

  useEffect(() => {
    if (!open) return undefined;
    let current = true;
    apiClient
      .get(path, { params: { page: 1, page_size: 25, ...(search && { search }) } })
      .then((res) => current && setFound((res.data?.data || []).map(option)))
      .catch(() => current && setFound([]));
    return () => {
      current = false;
    };
  }, [open, path, search]);

  // The name of an id that came with the URL.
  const known = !value || value === "0" || chosen?.id === value;
  useEffect(() => {
    if (known) return undefined;
    let current = true;
    apiClient
      .get(`${path}/${encodeURIComponent(value)}`)
      .then((res) => current && setChosen(option(res.data?.data || res.data)))
      .catch(() => {}); // its id shows
    return () => {
      current = false;
    };
  }, [known, path, value]);

  let selected = null;
  if (value === "0") selected = noOne || { id: "0", name: "None" };
  else if (value) selected = chosen?.id === value ? chosen : { id: value, name: `#${value}` };

  return (
    <Autocomplete
      size="small"
      sx={{ minWidth: 200 }}
      open={open}
      onOpen={() => setOpen(true)}
      onClose={() => setOpen(false)}
      options={noOne && !search ? [noOne, ...found] : found}
      filterOptions={(all) => all}
      getOptionLabel={(o) => o.name}
      getOptionKey={(o) => o.id}
      isOptionEqualToValue={(a, b) => a.id === b.id}
      value={selected}
      onChange={(_, o) => {
        setChosen(o);
        setText("");
        onChange(o ? o.id : "");
      }}
      onInputChange={(_, v, reason) => reason === "input" && setText(v)}
      noOptionsText="Nothing found"
      renderInput={(props) => <TextField {...props} label={label} placeholder="All" />}
    />
  );
};

export default ResourceFilter;
