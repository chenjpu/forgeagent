import { createClient } from "@connectrpc/connect";

import { AuditService } from "../gen/forgeagent/v1/audit_pb";
import { AuthService } from "../gen/forgeagent/v1/auth_pb";
import { ConfigService } from "../gen/forgeagent/v1/config_pb";
import { DLQService, DeliveryService, EventService } from "../gen/forgeagent/v1/delivery_pb";
import { ProjectService, WebhookService } from "../gen/forgeagent/v1/project_pb";
import { UsageService } from "../gen/forgeagent/v1/usage_pb";
import { ReplyService, StateService, WorkerService, AgentService } from "../gen/forgeagent/v1/runtime_pb";
import { SystemService } from "../gen/forgeagent/v1/system_pb";
import { UserService } from "../gen/forgeagent/v1/user_pb";
import { transport } from "./transport";

export const authClient = createClient(AuthService, transport);
export const userClient = createClient(UserService, transport);
export const systemClient = createClient(SystemService, transport);
export const projectClient = createClient(ProjectService, transport);
export const webhookClient = createClient(WebhookService, transport);
export const eventClient = createClient(EventService, transport);
export const deliveryClient = createClient(DeliveryService, transport);
export const dlqClient = createClient(DLQService, transport);
export const workerClient = createClient(WorkerService, transport);
export const stateClient = createClient(StateService, transport);
export const replyClient = createClient(ReplyService, transport);
export const agentClient = createClient(AgentService, transport);
export const usageClient = createClient(UsageService, transport);
export const auditClient = createClient(AuditService, transport);
export const configClient = createClient(ConfigService, transport);
