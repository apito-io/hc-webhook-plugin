export const PLUGIN_ID = "hc-webhook-plugin";

export function sdk() {
  const host = window.ApitoPluginSDK;
  if (!host) {
    throw new Error("ApitoPluginSDK missing");
  }
  return host;
}

export type WebhookEndpoint = {
  id: string;
  url: string;
  description?: string;
  events: string[];
  active: boolean;
  secret_hint: string;
  secret?: string;
  created_at?: string;
  last_status?: number;
  last_at?: string;
  last_error?: string;
};

// Event types the console can pick from. Families (invoice.*) take every event in them.
export const EVENT_OPTIONS: { value: string; label: string }[] = [
  { value: "document.*", label: "document.* — any content change" },
  { value: "document.created", label: "document.created" },
  { value: "document.updated", label: "document.updated" },
  { value: "document.deleted", label: "document.deleted" },
  { value: "user.signed_up", label: "user.signed_up — new signup" },
  { value: "error.raised", label: "error.raised" },
  { value: "payment.*", label: "payment.* — checkout payments" },
  { value: "invoice.*", label: "invoice.* — issued, paid, reversed" },
  { value: "invoice.paid", label: "invoice.paid" },
  { value: "subscription.*", label: "subscription.* — started, trial, replaced, expired" },
  { value: "subscription.expired", label: "subscription.expired" },
  { value: "tenant.created", label: "tenant.created — new customer" },
  { value: "project.*", label: "project.*" },
  { value: "plugin.status_changed", label: "plugin.status_changed" },
];
