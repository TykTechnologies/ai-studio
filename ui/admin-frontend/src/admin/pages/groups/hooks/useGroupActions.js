import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { teamsService } from "../../../services/teamsService";

const useGroupActions = (refreshGroups, setSnackbar) => {
  const navigate = useNavigate();
  const [selectedGroup, setSelectedGroup] = useState(null);
  const [warningDialogOpen, setWarningDialogOpen] = useState(false);

  const handleEdit = (group) => {
    if (group) {
      navigate(`/admin/groups/edit/${group.id}`);
    } else if (selectedGroup) {
      navigate(`/admin/groups/edit/${selectedGroup.id}`);
    }
  };

  const handleDelete = (group) => {
    if (group) {
      setSelectedGroup(group);
      setWarningDialogOpen(true);
    }
  };

  const handleCancelDelete = () => {
    setWarningDialogOpen(false);
    setSelectedGroup(null);
  };

  const handleConfirmDelete = async () => {
    if (selectedGroup) {
      try {
        await teamsService.deleteTeam(selectedGroup.id);
        setSnackbar({
          open: true,
          message: `Team "${selectedGroup.attributes.name}" deleted successfully!`,
          severity: "success",
        });
        refreshGroups();
      } catch (error) {
        console.error("Error deleting group", error);
        // Such as a policy pack that is still assigned to the team.
        const refused = error.response?.status === 409 && error.response.data?.errors?.[0]?.detail;
        setSnackbar({
          open: true,
          message: `Failed to delete team "${selectedGroup.attributes.name}".${refused ? ` Reason: ${refused}.` : ""}`,
          severity: "error",
        });
      } finally {
        handleCancelDelete();
      }
    }
  };

  const handleGroupClick = (group) => {
    navigate(`/admin/groups/${group.id}`);
  };

  const handleSelectedGroup = (group) => {
    if (group) {
      setSelectedGroup(group);
    }
  };

  return {
    selectedGroup,
    warningDialogOpen,
    handleEdit,
    handleDelete,
    handleCancelDelete,
    handleConfirmDelete,
    handleGroupClick,
    handleManageMembers: handleSelectedGroup,
    handleManageCatalogs: handleSelectedGroup,
  };
};

export default useGroupActions;