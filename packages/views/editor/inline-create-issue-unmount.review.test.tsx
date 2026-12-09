import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Issue } from "@multica/core/types";
import { QueryClientProvider } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { createQueryClient } from "@multica/core/query-client";

const toastErrorMock = vi.fn();
const recordAssigneePickMock = vi.fn();
const toastCustomMock = vi.fn();

vi.mock("@floating-ui/dom", () => ({
  autoUpdate: vi.fn((_ref: unknown, _el: unknown, update: () => void) => {
    update();
    return vi.fn();
  }),
  computePosition: vi.fn(() => Promise.resolve({ x: 100, y: 200 })),
  flip: vi.fn(),
  offset: vi.fn(),
  shift: vi.fn(),
}));

vi.mock("sonner", () => ({
  toast: {
    custom: (...args: unknown[]) => toastCustomMock(...args),
    dismiss: vi.fn(),
    error: (...args: unknown[]) => toastErrorMock(...args),
  },
}));

vi.mock("@multica/core/appearance", () => ({
  useReducedMotion: () => true,
}));

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "ws-1",
}));

vi.mock("@multica/core/api", () => ({ api: { createIssue: vi.fn() } }));

vi.mock("@multica/core/issue-statuses/hooks", () => ({
  useIssueStatuses: () => ({
    categoryOf: (s: string) => (s === "backlog" ? "unstarted" : "unstarted"),
    colorOf: () => undefined,
    iconOf: () => undefined,
  }),
}));

vi.mock("@multica/core/paths", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/paths")>();
  return { ...actual, useWorkspacePaths: () => actual.paths.workspace("acme") };
});

vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({
    getActorName: (_type: string, id: string) => (id === "agent-1" ? "Lambda" : id),
  }),
}));

vi.mock("../navigation", () => ({
  useOptionalNavigation: () => ({ push: vi.fn() }),
}));

vi.mock("../issues/utils/status-label", () => ({
  useStatusLabel: () => (s: string) => (s === "backlog" ? "Backlog" : "Todo"),
}));

vi.mock("../issues/components/pickers/status-picker", () => ({
  StatusPicker: ({
    triggerRender,
    onUpdate,
  }: {
    triggerRender: React.ReactElement;
    onUpdate: (u: { status: string }) => void;
  }) => (
    <div>
      {triggerRender}
      <button type="button" data-testid="pick-backlog" onClick={() => onUpdate({ status: "backlog" })}>
        Pick Backlog
      </button>
    </div>
  ),
}));

vi.mock("../issues/components/pickers/assignee-picker", () => ({
  AssigneePicker: ({
    triggerRender,
    onUpdate,
  }: {
    triggerRender: React.ReactElement;
    onUpdate: (u: { assignee_type: string; assignee_id: string }) => void;
  }) => (
    <div>
      {triggerRender}
      <button
        type="button"
        data-testid="pick-agent"
        onClick={() => onUpdate({ assignee_type: "agent", assignee_id: "agent-1" })}
      >
        Pick Agent
      </button>
    </div>
  ),
  useRecordAssigneePick: () => recordAssigneePickMock,
}));

vi.mock("../modals/create-issue", () => ({
  CreateRunHint: ({ status, assigneeId }: { status: string; assigneeId?: string }) => (
    <div data-testid="create-run-hint">
      hint:{status}:{assigneeId}
    </div>
  ),
}));

vi.mock("../common/actor-avatar", () => ({
  ActorAvatar: ({ actorId }: { actorId: string }) => <span>avatar:{actorId}</span>,
}));

vi.mock("../i18n", async () => {
  const editor = (await import("../locales/en/editor.json")).default;
  const modals = (await import("../locales/en/modals.json")).default;
  const issues = (await import("../locales/en/issues.json")).default;
  const map: Record<string, unknown> = { editor, modals, issues };
  return {
    useT: (ns: string) => ({
      t: (selector: (r: unknown) => string, vars?: Record<string, string>) => {
        let str = selector(map[ns]);
        if (vars) {
          for (const [k, v] of Object.entries(vars)) {
            str = str.replace(`{{${k}}}`, v);
          }
        }
        return str;
      },
    }),
  };
});

import { InlineCreateIssuePopover } from "./inline-create-issue-popover";

describe("inline create failure while leaving the document", () => {
  beforeEach(() => vi.clearAllMocks());

  it.each([false, true])("retains error feedback when unmounted=%s", async (leave) => {
    const client = createQueryClient();
    let reject!: (error: Error) => void;
    const pending = new Promise<Issue>((_resolve, fail) => { reject = fail; });
    vi.mocked(api.createIssue).mockReturnValueOnce(pending);
    const view = render(
      <QueryClientProvider client={client}>
        <InlineCreateIssuePopover
          anchor={null}
          initialTitle="Draft onboarding checklist"
          sourceDoc={{ id: "doc-1", title: "Team handbook" }}
          onCreated={vi.fn()}
          onOpenFullForm={vi.fn()}
          onClose={vi.fn()}
        />
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Create issue$/i }));
    await waitFor(() => expect(api.createIssue).toHaveBeenCalledOnce());
    if (leave) view.unmount();
    await act(async () => { reject(new Error("network unavailable")); });
    await waitFor(() => expect(client.getMutationCache().getAll()[0]?.state.status).toBe("error"));
    try {
      if (leave) {
        expect(toastErrorMock).toHaveBeenCalled();
      } else {
        expect(screen.getByRole("alert")).toHaveTextContent("network unavailable");
      }
    } finally {
      view.unmount();
      client.clear();
    }
  });
});
