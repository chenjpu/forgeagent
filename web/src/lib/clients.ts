import { createClient } from "@connectrpc/connect";

import { DLQService, EventService } from "../gen/forgeagent/v1/delivery_pb";
import { ProjectService, WebhookService } from "../gen/forgeagent/v1/project_pb";
import { ReplyService, StateService, WorkerService } from "../gen/forgeagent/v1/runtime_pb";
import { SystemService } from "../gen/forgeagent/v1/system_pb";
import { transport } from "./transport";

export const systemClient = createClient(SystemService, transport);
export const projectClient = createClient(ProjectService, transport);
export const webhookClient = createClient(WebhookService, transport);
export const eventClient = createClient(EventService, transport);
export const dlqClient = createClient(DLQService, transport);
export const workerClient = createClient(WorkerService, transport);
export const stateClient = createClient(StateService, transport);
export const replyClient = createClient(ReplyService, transport);
