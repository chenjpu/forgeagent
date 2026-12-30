import i18n from "./i18n";

function workflowSkipDetail(raw: string): string {
  const detail = raw.trim();
  if (!detail) return "";
  switch (detail) {
    case "no designated reviewers":
      return i18n.t("deliveries.skipDetailNoReviewers");
    case "pr not ready/mergeable":
      return i18n.t("deliveries.skipDetailPRNotMergeable");
    case "combined status unavailable":
      return i18n.t("deliveries.skipDetailStatusUnavailable");
    case "changes requested":
      return i18n.t("deliveries.skipDetailChangesRequested");
    case "auto-merge disabled":
      return i18n.t("deliveries.skipDetailAutoMergeDisabled");
    case "high-risk PR escalated for human review":
      return i18n.t("deliveries.skipDetailHighRisk");
    case "actor is not a project participant":
      return i18n.t("deliveries.skipDetailNonParticipant");
    case "issue is already closed":
      return i18n.t("deliveries.skipDetailIssueClosed");
    case "issue is already locked for implementation":
      return i18n.t("deliveries.skipDetailIssueLocked");
    case "no bot mention or trigger label":
      return i18n.t("deliveries.skipDetailNoTrigger");
    case "design already in progress":
      return i18n.t("deliveries.skipDetailDesignInProgress");
    case "no new design review comments":
      return i18n.t("deliveries.skipDetailNoReviewComments");
    case "review comments did not address the bot":
      return i18n.t("deliveries.skipDetailReviewNotAddressed");
    case "pull request is already merged or closed":
      return i18n.t("deliveries.skipDetailPRClosed");
    case "pull request not found":
      return i18n.t("deliveries.skipDetailPRNotFound");
    case "PR workflow not configured":
      return i18n.t("deliveries.skipDetailWorkflowNotConfigured");
    case "design approved; no automatic implementation started":
      return i18n.t("deliveries.skipDetailApprovedNoImpl");
  }
  if (detail.startsWith("checks not successful:")) {
    const state = detail.slice("checks not successful:".length).trim() || "unknown";
    return i18n.t("deliveries.skipDetailChecksNotSuccessful", { state });
  }
  if (detail.startsWith("waiting confirmation from ")) {
    const reviewer = detail.slice("waiting confirmation from ".length).trim();
    return i18n.t("deliveries.skipDetailWaitingConfirmation", { reviewer });
  }
  if (detail.startsWith("changes requested by ")) {
    const reviewer = detail.slice("changes requested by ".length).trim();
    return i18n.t("deliveries.skipDetailChangesRequestedBy", { reviewer });
  }
  return detail;
}

export function formatDeliverySkipReason(reason: string): string {
  const raw = (reason || "").trim();
  if (!raw) return "-";
  if (raw === "workflow_handled") {
    return i18n.t("deliveries.reasonWorkflowHandled");
  }
  if (raw.startsWith("workflow_handled:")) {
    const detail = workflowSkipDetail(raw.slice("workflow_handled:".length));
    const base = i18n.t("deliveries.reasonWorkflowHandled");
    return detail ? `${base}：${detail}` : base;
  }
  switch (raw) {
    case "not_triggered":
      return i18n.t("deliveries.reasonNotTriggered");
    case "project_paused":
      return i18n.t("deliveries.reasonProjectPaused");
    case "repo_mismatch":
      return i18n.t("deliveries.reasonRepoMismatch");
    case "resource_not_found":
      return i18n.t("deliveries.reasonResourceNotFound");
    case "unconfigured_project":
      return i18n.t("deliveries.reasonUnconfiguredProject");
    case "coalesced":
      return i18n.t("deliveries.reasonCoalesced");
    case "handled_without_reply":
      return i18n.t("deliveries.reasonHandledWithoutReply");
    default:
      return raw;
  }
}
