import React from "react";
import { Navigate, useParams } from "react-router-dom";

/**
 * /admin/spend-anomalies/:id, the link in events and admin notifications,
 * opens the anomaly in the page's drawer (?anomaly=:id).
 */
const AnomalyLinkRedirect = () => {
  const { id } = useParams();
  return <Navigate to={`/admin/spend-anomalies?anomaly=${encodeURIComponent(id)}`} replace />;
};

export default AnomalyLinkRedirect;
