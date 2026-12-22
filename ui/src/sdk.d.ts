export {};

declare global {
  interface Window {
    React: typeof import("react");
    antd: typeof import("antd");
    ApitoPluginSDK: {
      version: string;
      register: (config: Record<string, unknown>) => void;
      projectId: () => string;
      rest: (pluginId: string) => {
        get: (path: string, init?: RequestInit) => Promise<unknown>;
        post: (path: string, body?: unknown, init?: RequestInit) => Promise<unknown>;
      };
      notify: {
        success: (msg: string) => void;
        error: (msg: string) => void;
      };
    };
  }
}
