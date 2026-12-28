import { DeleteOutlined, EditOutlined, PlusOutlined, SearchOutlined } from "@ant-design/icons";
import { App, Button, Card, Form, Input, Modal, Select, Space, Switch, Table, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import { useMe } from "../features/auth/hooks";
import { userClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { matchesQuery } from "../lib/filter";
import { POLL_SLOW_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import type { User } from "../gen/forgeagent/v1/user_pb";

interface UserFormValues {
  username: string;
  display_name?: string;
  role: string;
  password?: string;
  disabled?: boolean;
}

const roles = ["owner", "admin", "operator", "viewer"] as const;

function roleColor(role: string): string {
  switch (role) {
    case "owner":
      return "gold";
    case "admin":
      return "blue";
    case "operator":
      return "green";
    default:
      return "default";
  }
}

export function UsersPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const me = useMe();
  const [form] = Form.useForm<UserFormValues>();
  const [formOpen, setFormOpen] = useState(false);
  const [editUsername, setEditUsername] = useState<string | null>(null);
  const [query, setQuery] = useState("");

  const users = useQuery({
    queryKey: ["users"],
    queryFn: () => userClient.listUsers({}),
    ...pollQuery(POLL_SLOW_MS),
  });
  const userRows = useMemo(() => users.data?.users ?? [], [users.data?.users]);
  const filteredUsers = useMemo(
    () =>
      userRows.filter((u) =>
        matchesQuery(
          query,
          u.username,
          u.displayName,
          u.role,
          t(`roles.${u.role}`, { defaultValue: u.role }),
          u.disabled ? t("users.disabledState") : t("users.enabled"),
        ),
      ),
    [query, t, userRows],
  );
  const hasFilters = Boolean(query.trim());

  const createUser = useMutation({
    mutationFn: (input: UserFormValues) =>
      userClient.createUser({
        username: input.username.trim(),
        displayName: (input.display_name ?? "").trim(),
        password: input.password ?? "",
        role: input.role,
      }),
    onSuccess: async (res) => {
      message.success(t("users.saved", { username: res.user?.username ?? "" }));
      setFormOpen(false);
      await queryClient.invalidateQueries({ queryKey: ["users"] });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const updateUser = useMutation({
    mutationFn: (input: UserFormValues) =>
      userClient.updateUser({
        username: input.username.trim(),
        displayName: (input.display_name ?? "").trim(),
        role: input.role,
        disabled: Boolean(input.disabled),
        password: input.password ?? "",
      }),
    onSuccess: async (res) => {
      message.success(t("users.saved", { username: res.user?.username ?? "" }));
      setFormOpen(false);
      setEditUsername(null);
      await queryClient.invalidateQueries({ queryKey: ["users"] });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const deleteUser = useMutation({
    mutationFn: (username: string) => userClient.deleteUser({ username }),
    onSuccess: async (res) => {
      message.success(t("users.deleted", { username: res.deleted }));
      await queryClient.invalidateQueries({ queryKey: ["users"] });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  useEffect(() => {
    if (!formOpen) return;
    const u = editUsername ? users.data?.users.find((x) => x.username === editUsername) : undefined;
    form.setFieldsValue({
      username: u?.username ?? "",
      display_name: u?.displayName ?? "",
      role: u?.role || "viewer",
      password: "",
      disabled: u?.disabled ?? false,
    });
  }, [formOpen, editUsername, users.data, form]);

  const openCreate = () => {
    setEditUsername(null);
    setFormOpen(true);
  };

  const openEdit = (username: string) => {
    setEditUsername(username);
    setFormOpen(true);
  };

  const handleSave = async () => {
    const values = await form.validateFields();
    if (editUsername) await updateUser.mutateAsync(values);
    else await createUser.mutateAsync(values);
  };

  const confirmDelete = (username: string) => {
    modal.confirm({
      title: t("users.deleteConfirm", { username }),
      okButtonProps: { danger: true },
      onOk: () => deleteUser.mutateAsync(username),
    });
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("users.title")}</h2>
          <p className="page-subtitle">{t("users.subtitle")}</p>
        </div>
        <Space align="center" size={12} className="page-header-actions">
          <AutoRefresh
            intervalMs={POLL_SLOW_MS}
            updatedAt={users.dataUpdatedAt}
            loading={users.isFetching}
            onRefresh={() => users.refetch()}
          />
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            {t("users.newUser")}
          </Button>
        </Space>
      </div>

      <Card style={{ marginBottom: 16 }}>
        <Typography.Text strong>{t("users.rolesHint")}</Typography.Text>
        <ul style={{ margin: "8px 0 0", paddingLeft: 20, color: "rgba(0,0,0,.65)" }}>
          <li>{t("users.roleOwnerDesc")}</li>
          <li>{t("users.roleAdminDesc")}</li>
          <li>{t("users.roleOperatorDesc")}</li>
          <li>{t("users.roleViewerDesc")}</li>
        </ul>
      </Card>

      <Card>
        <AsyncView
          query={users}
          isEmpty={(d) => d.users.length === 0}
          emptyTitle={t("users.empty")}
          onRetry={() => void users.refetch()}
          retrying={users.isFetching}
        >
          {() => (
            <>
              <Space wrap className="table-toolbar" size={12}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  placeholder={t("users.searchPlaceholder")}
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                />
                <Button onClick={() => setQuery("")} disabled={!hasFilters}>
                  {t("common.clearFilters")}
                </Button>
                <Typography.Text type="secondary">
                  {t("common.totalItems", { total: filteredUsers.length })}
                </Typography.Text>
              </Space>
              <Table<User>
                rowKey="username"
                size="middle"
                pagination={{
                  pageSize: 10,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                locale={{ emptyText: hasFilters ? t("users.emptyFiltered") : t("common.empty") }}
                dataSource={filteredUsers}
                scroll={{ x: 900 }}
              columns={[
                {
                  title: t("users.username"),
                  dataIndex: "username",
                  render: (_: string, u) => (
                    <div>
                      <Typography.Text strong>{u.username}</Typography.Text>
                      <div style={{ color: "rgba(0,0,0,.45)" }}>{u.displayName || "-"}</div>
                    </div>
                  ),
                },
                {
                  title: t("users.role"),
                  dataIndex: "role",
                  render: (role: string) => (
                    <Tag color={roleColor(role)}>{t(`roles.${role}`, { defaultValue: role })}</Tag>
                  ),
                },
                {
                  title: t("users.status"),
                  dataIndex: "disabled",
                  render: (disabled: boolean) => (
                    <Tag color={disabled ? "default" : "success"}>
                      {disabled ? t("users.disabledState") : t("users.enabled")}
                    </Tag>
                  ),
                },
                { title: t("users.createdAt"), dataIndex: "createdAt", render: (v) => formatDateTime(v) },
                { title: t("users.updatedAt"), dataIndex: "updatedAt", render: (v) => formatDateTime(v) },
                {
                  title: t("common.actions"),
                  render: (_: unknown, u) => (
                    <Space size={4}>
                      <Button size="small" icon={<EditOutlined />} onClick={() => openEdit(u.username)}>
                        {t("common.edit")}
                      </Button>
                      <Button
                        size="small"
                        danger
                        icon={<DeleteOutlined />}
                        disabled={u.username === me.data?.user?.username}
                        title={u.username === me.data?.user?.username ? t("users.cannotDeleteSelf") : undefined}
                        loading={deleteUser.isPending}
                        onClick={() => confirmDelete(u.username)}
                      >
                        {t("common.delete")}
                      </Button>
                    </Space>
                  ),
                },
                ]}
              />
            </>
          )}
        </AsyncView>
      </Card>

      <Modal
        open={formOpen}
        title={editUsername ? t("users.editUser") : t("users.newUser")}
        width={520}
        onCancel={() => {
          setFormOpen(false);
          setEditUsername(null);
        }}
        onOk={() => void handleSave()}
        okText={t("common.save")}
        cancelText={t("common.cancel")}
        confirmLoading={createUser.isPending || updateUser.isPending}
        destroyOnHidden
      >
        <Form form={form} layout="vertical" requiredMark={false}>
          <Form.Item
            label={t("users.username")}
            name="username"
            rules={[{ required: true, message: t("users.requiredUsername") }]}
          >
            <Input disabled={Boolean(editUsername)} placeholder={t("users.usernamePlaceholder")} />
          </Form.Item>
          <Form.Item label={t("users.displayName")} name="display_name">
            <Input />
          </Form.Item>
          <Form.Item
            label={t("users.role")}
            name="role"
            rules={[{ required: true, message: t("users.requiredRole") }]}
          >
            <Select
              options={roles.map((r) => ({
                value: r,
                label: `${t(`roles.${r}`)} (${r})`,
              }))}
            />
          </Form.Item>
          <Form.Item
            label={t("users.password")}
            name="password"
            rules={
              editUsername
                ? []
                : [
                    { required: true, message: t("users.requiredPassword") },
                    { min: 8, message: t("users.passwordMin") },
                  ]
            }
          >
            <Input.Password
              autoComplete="new-password"
              placeholder={
                editUsername ? t("users.passwordEditPlaceholder") : t("users.passwordCreatePlaceholder")
              }
            />
          </Form.Item>
          <Form.Item label={t("users.disabled")} name="disabled" valuePropName="checked">
            <Switch />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
}
