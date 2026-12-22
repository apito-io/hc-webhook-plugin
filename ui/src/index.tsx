import { PLUGIN_ID, sdk } from "./host";
import WebhookSettings from "./settings";

sdk().register({
  name: PLUGIN_ID,
  version: "0.2.0",
  displayName: "Webhooks",
  settings: {
    label: "Event webhooks",
    section: "plugins",
    component: "WebhookSettings",
  },
  components: {
    settings: { WebhookSettings },
  },
});
