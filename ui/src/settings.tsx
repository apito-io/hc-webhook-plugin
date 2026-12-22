import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  Alert,
  Button,
  Empty,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Spin,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
} from "antd";
import { EVENT_OPTIONS, PLUGIN_ID, sdk, type WebhookEndpoint } from "./host";

const { Text, Paragraph } = Typography;

type FormValues = { url: string; description?: string; events?: string[] };

function errorText(err: unknown, fallback: string) {
  return err instanceof Error && err.message ? err.message : fallback;
}

export default function WebhookSettings() {
  const host = sdk();
  const projectId = host.projectId();
  const rest = useMemo(() => host.rest(PLUGIN_ID), [host]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [endpoints, setEndpoints] = useState<WebhookEndpoint[]>([]);
  const [editing, setEditing] = useState<WebhookEndpoint | "new" | null>(null);
  const [saving, setSaving] = useState(false);
  const [secret, setSecret] = useState<{ url: string; value: string } | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [form] = Form.useForm<FormValues>();

  const load = useCallback(async () => {
    if (!projectId) return;
    setLoading(true);
    setError(null);
    try {
      const body = (await rest.get("/endpoints")) as { endpoints?: WebhookEndpoint[] };
      setEndpoints(Array.isArray(body.endpoints) ? body.endpoints : []);
    } catch (err) {
      setError(errorText(err, "Could not load the endpoints"));
    } finally {
      setLoading(false);
    }
  }, [projectId, rest]);

  useEffect(() => {
    void load();
  }, [load]);

  const openNew = () => setEditing("new");
  const openEdit = (ep: WebhookEndpoint) => setEditing(ep);

  // The form mounts with the modal (destroyOnClose), so it starts from initialValues.
  const formValues =
    editing && editing !== "new"
      ? { url: editing.url, description: editing.description, events: editing.events ?? [] }
      : { url: "", description: "", events: [] };

  const save = async () => {
    const values = await form.validateFields();
    setSaving(true);
    try {
      const body = {
        url: values.url.trim(),
        description: values.description || "",
        events: values.events || [],
      };
      if (editing === "new") {
        const created = (await rest.post("/endpoints", body)) as WebhookEndpoint;
        if (created.secret) setSecret({ url: created.url, value: created.secret });
        host.notify.success("Endpoint added");
      } else if (editing) {
        await rest.post("/endpoints/update", { id: editing.id, ...body });
        host.notify.success("Endpoint saved");
      }
      setEditing(null);
      await load();
    } catch (err) {
      host.notify.error(errorText(err, "Could not save the endpoint"));
    } finally {
      setSaving(false);
    }
  };

  const setActive = async (ep: WebhookEndpoint, active: boolean) => {
    setBusy(ep.id);
    try {
      await rest.post("/endpoints/update", { id: ep.id, active });
      await load();
    } catch (err) {
      host.notify.error(errorText(err, "Could not change the endpoint"));
    } finally {
      setBusy(null);
    }
  };

  const rotate = async (ep: WebhookEndpoint) => {
    setBusy(ep.id);
    try {
      const res = (await rest.post("/endpoints/rotate", { id: ep.id })) as WebhookEndpoint;
      if (res.secret) setSecret({ url: res.url, value: res.secret });
      await load();
    } catch (err) {
      host.notify.error(errorText(err, "Could not rotate the secret"));
    } finally {
      setBusy(null);
    }
  };

  const remove = async (ep: WebhookEndpoint) => {
    setBusy(ep.id);
    try {
      await rest.post("/endpoints/delete", { id: ep.id });
      host.notify.success("Endpoint removed");
      await load();
    } catch (err) {
      host.notify.error(errorText(err, "Could not remove the endpoint"));
    } finally {
      setBusy(null);
    }
  };

  const sendTest = async (ep: WebhookEndpoint) => {
    setBusy(ep.id);
    try {
      const res = (await rest.post("/endpoints/test", { id: ep.id })) as {
        ok?: boolean;
        status?: number;
        error?: string;
      };
      if (res.ok) {
        host.notify.success(`Test event delivered (HTTP ${res.status})`);
      } else {
        host.notify.error(res.error || `The receiver answered HTTP ${res.status}`);
      }
      await load();
    } catch (err) {
      host.notify.error(errorText(err, "Could not send the test event"));
    } finally {
      setBusy(null);
    }
  };

  const copySecret = async () => {
    if (!secret) return;
    try {
      await navigator.clipboard.writeText(secret.value);
      host.notify.success("Secret copied");
    } catch {
      host.notify.error("Copy failed: select the secret and copy it by hand");
    }
  };

  if (!projectId) {
    return <Empty description="Open a project to manage its webhooks" />;
  }

  const columns = [
    {
      title: "Endpoint",
      key: "url",
      render: (_: unknown, ep: WebhookEndpoint) => (
        <div>
          <Text strong copyable={{ text: ep.url }} style={{ wordBreak: "break-all" }}>
            {ep.url}
          </Text>
          {ep.description ? (
            <div>
              <Text type="secondary">{ep.description}</Text>
            </div>
          ) : null}
          <div>
            <Text type="secondary" style={{ fontSize: 12 }}>
              Secret {ep.secret_hint}
            </Text>
          </div>
        </div>
      ),
    },
    {
      title: "Events",
      key: "events",
      render: (_: unknown, ep: WebhookEndpoint) =>
        ep.events.length === 0 ? (
          <Tag>All events</Tag>
        ) : (
          <Space size={[4, 4]} wrap>
            {ep.events.map((e) => (
              <Tag key={e}>{e}</Tag>
            ))}
          </Space>
        ),
    },
    {
      title: "Last delivery",
      key: "last",
      render: (_: unknown, ep: WebhookEndpoint) => {
        if (!ep.last_at) return <Text type="secondary">None yet</Text>;
        const ok = !ep.last_error;
        const when = new Date(ep.last_at).toLocaleString();
        return (
          <Tooltip title={ep.last_error || when}>
            <Space direction="vertical" size={0}>
              <Tag color={ok ? "green" : "red"}>
                {ok ? "Delivered" : "Failed"}
                {ep.last_status ? ` · HTTP ${ep.last_status}` : ""}
              </Tag>
              <Text type="secondary" style={{ fontSize: 12 }}>
                {when}
              </Text>
            </Space>
          </Tooltip>
        );
      },
    },
    {
      title: "On",
      key: "active",
      width: 70,
      render: (_: unknown, ep: WebhookEndpoint) => (
        <Switch
          checked={ep.active}
          loading={busy === ep.id}
          onChange={(v) => void setActive(ep, v)}
          aria-label={ep.active ? "Turn deliveries off" : "Turn deliveries on"}
        />
      ),
    },
    {
      title: "",
      key: "actions",
      width: 290,
      render: (_: unknown, ep: WebhookEndpoint) => (
        <Space size={4} wrap>
          <Button size="small" onClick={() => void sendTest(ep)} disabled={busy === ep.id || !ep.active}>
            Send test event
          </Button>
          <Button size="small" onClick={() => openEdit(ep)}>
            Edit
          </Button>
          <Popconfirm
            title="Rotate the signing secret?"
            description="The old secret stops working at once. Update your receiver with the new one."
            okText="Rotate"
            onConfirm={() => rotate(ep)}
          >
            <Button size="small" disabled={busy === ep.id}>
              Rotate secret
            </Button>
          </Popconfirm>
          <Popconfirm
            title="Remove this endpoint?"
            description="Events stop going to this URL."
            okText="Remove"
            okButtonProps={{ danger: true }}
            onConfirm={() => remove(ep)}
          >
            <Button size="small" danger disabled={busy === ep.id}>
              Remove
            </Button>
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <div>
      <Paragraph type="secondary">
        Each endpoint gets a POST with the event as JSON. Check the{" "}
        <Text code>X-Apito-Signature</Text> header: it is <Text code>sha256=</Text> followed by the
        HMAC-SHA256 of the body with the endpoint's secret. Use{" "}
        <Text code>X-Apito-Event-Id</Text> to skip an event you already handled. Any answer other
        than 2xx is retried later (1 minute, 5 minutes, 30 minutes, 2 hours, 6 hours).
      </Paragraph>
      {error ? (
        <Alert
          type="error"
          showIcon
          message={error}
          action={
            <Button size="small" onClick={() => void load()}>
              Retry
            </Button>
          }
          style={{ marginBottom: 16 }}
        />
      ) : null}
      <div style={{ display: "flex", justifyContent: "flex-end", marginBottom: 12 }}>
        <Button type="primary" onClick={openNew}>
          Add endpoint
        </Button>
      </div>
      {loading ? (
        <div style={{ textAlign: "center", padding: 32 }}>
          <Spin />
        </div>
      ) : (
        <Table<WebhookEndpoint>
          rowKey="id"
          size="middle"
          dataSource={endpoints}
          columns={columns}
          pagination={false}
          locale={{
            emptyText: (
              <Empty description="No endpoints yet. Add one to send this project's events to your own URL." />
            ),
          }}
        />
      )}

      <Modal
        open={editing !== null}
        title={editing === "new" ? "Add endpoint" : "Edit endpoint"}
        okText={editing === "new" ? "Add" : "Save"}
        confirmLoading={saving}
        onOk={() => void save()}
        onCancel={() => setEditing(null)}
        destroyOnClose
      >
        <Form
          key={editing && editing !== "new" ? editing.id : "new"}
          form={form}
          layout="vertical"
          preserve={false}
          initialValues={formValues}
        >
          <Form.Item
            name="url"
            label="URL"
            rules={[
              { required: true, message: "Enter the receiver URL" },
              { type: "url", message: "Enter a full URL, such as https://example.com/hooks/apito" },
            ]}
          >
            <Input placeholder="https://example.com/hooks/apito" autoComplete="off" />
          </Form.Item>
          <Form.Item name="events" label="Events" extra="Leave empty to send every event.">
            <Select
              mode="multiple"
              allowClear
              placeholder="All events"
              options={EVENT_OPTIONS}
              optionFilterProp="label"
            />
          </Form.Item>
          <Form.Item name="description" label="Note">
            <Input placeholder="What this endpoint is for" maxLength={200} />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        open={secret !== null}
        title="Signing secret"
        onCancel={() => setSecret(null)}
        footer={[
          <Button key="copy" onClick={() => void copySecret()}>
            Copy
          </Button>,
          <Button key="done" type="primary" onClick={() => setSecret(null)}>
            Done
          </Button>,
        ]}
      >
        <Paragraph>
          This is the only time the secret is shown. Store it with the receiver at{" "}
          <Text strong style={{ wordBreak: "break-all" }}>
            {secret?.url}
          </Text>
          .
        </Paragraph>
        <Input.TextArea value={secret?.value} readOnly autoSize aria-label="Signing secret" />
      </Modal>
    </div>
  );
}
