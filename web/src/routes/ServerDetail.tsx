import { lazy, Suspense, useState } from "react";
import { useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { Button, Tab, Tabs } from "@heroui/react";
import {
  AlertTriangle,
  Archive,
  ChartColumn,
  FileCode2,
  FolderOpen,
  History,
  LayoutDashboard,
  Loader2,
  Package,
  Play,
  Puzzle,
  RadioTower,
  RotateCw,
  ScrollText,
  Settings as SettingsIcon,
  Skull,
  Sparkles,
  Square,
  Sunrise,
  Terminal,
  Users,
  type LucideIcon,
} from "lucide-react";
import { createResourceClient, type LifecycleVerb } from "@/lib/endpoints";
import { useGameCodes } from "@/lib/useGameCodes";
import { resolveConsoleMode, serverHasMods, serverHasModpacks } from "@/lib/capabilities";
import { useMe } from "@/lib/auth";
import { useAssistantStatus } from "@/lib/assistant";
import { AssistantPanel } from "@/components/assistant/AssistantPanel";
import { PhaseChip } from "@/components/ui/PhaseChip";
import { GameIcon } from "@/components/ui/GameIcon";
import { capitalize, formatUptime, ignoreRejection } from "@/lib/utils";
import { ServerActionsMenu } from "@/components/server/ServerActionsMenu";
import { ServerStatCards } from "@/components/server/ServerStatCards";
import { CaptureWidget } from "@/components/CaptureWidget";
import { ErrorBanner } from "@/components/ui/ErrorBanner";
import { ResourceTargetProvider, useResourceClient, useResourceTarget, useResourceAccess, resourceCan, resourceKey, type ResourceTarget, type ServerAccessResponse } from "@/lib/resourceTarget";
import { APIError, createRequestClient } from "@/lib/api";
import { Git } from "@/lib/repositories";
import { DEFAULT_NAMESPACE } from "@/lib/cluster";
import { ErrorCard } from "@/components/ui/ErrorCard";
import { LoadingCard } from "@/components/ui/LoadingCard";

import { OverviewTab } from "./tabs/Overview";
import { EventsTab } from "./tabs/Events";
import { LogsTab } from "./tabs/Logs";
import { ModsTab } from "./tabs/Mods";
import { ModpacksTab } from "./tabs/Modpacks";
import { PlayersTab } from "./tabs/Players";
import { BackupsTab } from "./tabs/Backups";
import { SettingsTab } from "./tabs/Settings";
import { ServerGitTab } from "./tabs/Git";
import { useOptionalIntl } from "@/lib/i18n/format";
import { conditionMessageText } from "@/lib/i18n/conditionMessage";
import { defineMessages, type MessageDescriptor } from "react-intl";

// Console (xterm) and Files (Monaco) bring in heavy vendor deps; load on demand.
const ConsoleTab = lazy(() =>
  import("./tabs/Console").then((m) => ({ default: m.ConsoleTab })),
);
const FilesTab = lazy(() =>
  import("./tabs/Files").then((m) => ({ default: m.FilesTab })),
);
const StatisticsTab = lazy(() =>
  import("./tabs/Statistics").then((m) => ({ default: m.StatisticsTab })),
);

type TabKey =
  | "overview" | "statistics" | "assistant" | "events" | "console" | "logs" | "files" | "git" | "mods" | "modpacks" | "players" | "backups" | "capture" | "settings";

const TAB_LABELS = defineMessages({
  overview: { id: "web.routes.server_detail.tab_overview", defaultMessage: "Overview", description: "Server detail: label of the Overview tab" },
  statistics: { id: "web.routes.server_detail.tab_statistics", defaultMessage: "Statistics", description: "Server detail: label of the Statistics tab with the server's history charts" },
  assistant: { id: "web.routes.server_detail.tab_assistant", defaultMessage: "Assistant", description: "Server detail: label of the Assistant tab" },
  events: { id: "web.routes.server_detail.tab_events", defaultMessage: "Events", description: "Server detail: label of the Events tab" },
  console: { id: "web.routes.server_detail.tab_console", defaultMessage: "Console", description: "Server detail: label of the Console tab" },
  logs: { id: "web.routes.server_detail.tab_logs", defaultMessage: "Logs", description: "Server detail: label of the Logs tab" },
  files: { id: "web.routes.server_detail.tab_files", defaultMessage: "Files", description: "Server detail: label of the Files tab" },
  git: { id: "web.routes.server_detail.tab_git", defaultMessage: "Git", description: "Server detail: label of the Git tab, shown when the server's data folder is a Git repository" },
  mods: { id: "web.routes.server_detail.tab_mods", defaultMessage: "Mods", description: "Server detail: label of the Mods tab" },
  modpacks: { id: "web.routes.server_detail.tab_modpacks", defaultMessage: "Modpacks", description: "Server detail: label of the Modpacks tab" },
  players: { id: "web.routes.server_detail.tab_players", defaultMessage: "Players", description: "Server detail: label of the Players tab" },
  backups: { id: "web.routes.server_detail.tab_backups", defaultMessage: "Backups", description: "Server detail: label of the Backups tab" },
  capture: { id: "web.routes.server_detail.tab_capture", defaultMessage: "Capture", description: "Server detail: label of the Capture tab" },
  settings: { id: "web.routes.server_detail.tab_settings", defaultMessage: "Settings", description: "Server detail: label of the Settings tab" },
});

const tabs: Array<{ key: TabKey; label: MessageDescriptor; icon: LucideIcon }> = [
  { key: "overview", label: TAB_LABELS.overview, icon: LayoutDashboard },
  { key: "console",  label: TAB_LABELS.console,  icon: Terminal },
  { key: "files",    label: TAB_LABELS.files,    icon: FolderOpen },
  { key: "git",      label: TAB_LABELS.git,      icon: FileCode2 },
  { key: "logs",     label: TAB_LABELS.logs,     icon: ScrollText },
  { key: "backups",  label: TAB_LABELS.backups,  icon: Archive },
  { key: "statistics", label: TAB_LABELS.statistics, icon: ChartColumn },
  { key: "assistant", label: TAB_LABELS.assistant, icon: Sparkles },
  { key: "events",   label: TAB_LABELS.events,   icon: History },
  { key: "mods",     label: TAB_LABELS.mods,     icon: Puzzle },
  { key: "modpacks", label: TAB_LABELS.modpacks, icon: Package },
  { key: "players",  label: TAB_LABELS.players,  icon: Users },
  { key: "capture",  label: TAB_LABELS.capture,  icon: RadioTower },
  { key: "settings", label: TAB_LABELS.settings, icon: SettingsIcon },
];

export function ServerDetailPage() {
  const { name } = useParams({ from: "/app-layout/servers/$name" });
  const { ns = DEFAULT_NAMESPACE, cluster = "local" } = useSearch({ from: "/app-layout/servers/$name" });
  return <ResolveServerDetail key={JSON.stringify([cluster, ns, name])} target={{ cluster, namespace: ns, name }} />;
}

function ResolveServerDetail({ target }: { target: ResourceTarget }) {
  const intl = useOptionalIntl();
  const server = useQuery({
    queryKey: resourceKey(target, "server"),
    queryFn: ({ signal }) => createResourceClient(target, signal).Servers.get(target.name, target.namespace),
  });
  const resolved = { ...target, namespace: server.data?.metadata.namespace ?? target.namespace, uid: server.data?.metadata.uid };
  const access = useQuery({
    queryKey: resourceKey(resolved, "access"),
    queryFn: ({ signal }) => createRequestClient(resolved, signal).api<ServerAccessResponse>(
      `/servers/${encodeURIComponent(target.name)}/access`,
    ),
    enabled: !!server.data,
  });
  const retry = () => { void server.refetch(); void access.refetch(); };
  if (server.error || access.error) return <div className="p-6"><ErrorCard message={intl.formatMessage({ id: "web.routes.server_detail.this_server_could_not_be_loaded_at_its", defaultMessage: "This server could not be loaded at its recorded location. Check your access and the site's connection.", description: "Server detail: error card shown when the server or the user's access to it cannot be loaded at its recorded location; a retry button is on the card" })} onRetry={retry} /></div>;
  if (!server.data || !access.data) return <div className="p-6"><LoadingCard message={intl.formatMessage({ id: "web.routes.server_detail.loading_server", defaultMessage: "Loading server…", description: "Server detail: loading text shown while the server and the user's access to it are being fetched" })} /></div>;
  const authorized = access.data.target;
  if (authorized.cluster !== resolved.cluster || authorized.namespace !== resolved.namespace || authorized.name !== resolved.name || (resolved.uid && authorized.uid !== resolved.uid)) {
    return <div className="p-6"><ErrorCard message={intl.formatMessage({ id: "web.routes.server_detail.this_server_changed_while_it_was_being", defaultMessage: "This server changed while it was being loaded. Reload its current identity before continuing.", description: "Server detail: error card shown when the server's identity no longer matches the one the link was for; asks the user to reload its current identity" })} onRetry={retry} /></div>;
  }
  return (
    <ResourceTargetProvider target={resolved} access={access.data}>
      <ServerDetailView key={JSON.stringify(resourceKey(resolved))} lookupTarget={target} />
    </ResourceTargetProvider>
  );
}

function ServerDetailView({ lookupTarget }: { lookupTarget: ResourceTarget }) {
  const intl = useOptionalIntl();
  const target = useResourceTarget(lookupTarget);
  const clusterId = target.cluster;
  const name = target.name;
  const ns = target.namespace;
  const client = useResourceClient();
  const { Servers } = client;
  const access = useResourceAccess();
  const { tab: requestedTab } = useSearch({ from: "/app-layout/servers/$name" });
  const [tab, setTab] = useState<TabKey>((requestedTab as TabKey | undefined) ?? "overview");
  const [settingsDirty, setSettingsDirty] = useState(false);
  const qc = useQueryClient();
  const nav = useNavigate();
  const { data: me } = useMe();
  const assistant = useAssistantStatus();
  const { _splat: filesSplat } = useParams({ strict: false });
  const filesPath = filesSplat === undefined ? null : `/${filesSplat}`;
  const activeTab = filesPath === null ? tab : "files";

  function openFiles(path: string) {
    void nav({ to: "/servers/$name/files/$", params: { name, _splat: path.replace(/^\/+/, "") }, search: true });
  }

  function selectTab(key: TabKey) {
    if (key === "files") return openFiles("/");
    setTab(key);
    if (filesPath !== null) void nav({ to: "/servers/$name", params: { name }, search: true });
  }

  const { data: gs } = useQuery({
    queryKey: resourceKey(lookupTarget, "server"),
    queryFn: ({ signal }) => client.withSignal(signal).Servers.get(name, ns),
    refetchInterval: settingsDirty ? false : 5_000,
  });

  const templateName = gs?.spec.templateRef.name;
  const { data: tmpl } = useQuery({
    queryKey: resourceKey(target, "template", templateName),
    queryFn: ({ signal }) => client.withSignal(signal).Templates.forServer(templateName as string, name, ns),
    enabled: !!templateName,
  });

  const { gameCodes } = useGameCodes(clusterId);

  const act = useMutation({
    mutationFn: (verb: LifecycleVerb) => Servers.lifecycle(name, verb, ns, clusterId),
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: resourceKey(lookupTarget, "server") });
      await qc.invalidateQueries({ queryKey: ["fleet"] });
    },
  });

  const phase = gs?.status?.phase;
  // The operator's derivePhase reports Stopping (not Suspended) for the
  // whole graceful-drain window even after status.idle.asleep flips true —
  // players may still be connected. Excluding Stopping keeps the badge
  // honest and keeps the Wake button from appearing on a server that is
  // still shutting down, not actually asleep yet.
  const asleep = gs?.status?.idle?.asleep === true && phase !== "Stopping";
  const running = phase === "Running";
  const stopping = phase === "Stopping";
  // While provisioning, the operator refines the Progressing condition
  // with what the pod is doing (pulling image, installing server files,
  // waiting for the agent) — surface it under the phase badge.
  const provisioning = phase === "Starting" || phase === "Pending";
  const progressMessage = conditionMessageText(
    intl,
    gs?.status?.conditions?.find((c) => c.type === "Progressing"),
    gs?.status?.conditionArgs,
  );
  // When startup terminally fails the operator sets phase=Failed and puts
  // the reason on the Ready condition (image pull, crash-loop, exit). Both
  // the operator's escalation and a build-error setPhase write Ready, so
  // read the failure message from there.
  const failed = phase === "Failed";
  const failureMessage = conditionMessageText(
    intl,
    gs?.status?.conditions?.find((c) => c.type === "Ready"),
    gs?.status?.conditionArgs,
  );
  // Gate lifecycle actions on phase so they aren't fired during a
  // transition (Starting/Stopping/Pending): Start only from a stopped
  // state, Restart only while Running, Stop also while Starting, and Kill
  // while Starting or Stopping so a hung boot or drain can be ended. act.isPending blocks
  // duplicate mutations from a double-click. When asleep, Start is a silent
  // no-op (spec.suspend is already false) — only :wake clears the operator's
  // sleep marker.
  const canStart = (phase === "Stopped" || phase === "Suspended" || phase === "Failed") && !asleep;
  const version = gs?.status?.agent?.gameVersion;
  const uptime = formatUptime(gs?.status?.startedAt, intl);

  // Tab visibility is driven by the template: a game with no console
  // (consoleMode none / no RCON) hides the Console tab. Logs is always
  // available — the tab streams the container's stdout (install/startup
  // output) via the pod-log API, which needs no logPath; the configured
  // game-log file is just an extra source the tab offers when logPath is
  // set. While the template is still loading we show everything.
  const consoleAvailable = !!access?.canConsole && (!tmpl || resolveConsoleMode(tmpl) !== "none");
  // Mods only appears when this server actually has a mod directory — the
  // template declares the capability AND (for the per-loader model) the
  // active version's loader maps to one. Hidden for e.g. vanilla servers.
  const modsAvailable = serverHasMods(tmpl, gs);
  // Modpacks appears when the template offers modpacks AND the active
  // version's loader can run one — hidden for vanilla and plugin loaders
  // (e.g. Paper), which can't load a Modrinth/Forge modpack.
  const modpacksAvailable = serverHasModpacks(tmpl, gs);
  // Hide Capture only on a confirmed denial. While /users/me is loading or
  // after it failed, permissions are unknown: keep the tab reachable so the
  // widget can show its checking / identity-unavailable (retry) state, with
  // the capture controls still closed.
  const captureTabVisible = !me || resourceCan(access?.permissions ?? [], "captures:manage");
  const gitEnabling = gs?.metadata.annotations?.["gameplane.local/git"] === "true";
  const gitOffline = !!phase && !running && !provisioning;
  const gitProbe = useQuery({
    queryKey: resourceKey(target, "git-probe"),
    queryFn: ({ signal }) => Git.status(target, signal),
    enabled: clusterId === "local" && !gitOffline,
    retry: false,
    refetchInterval: (query) => (gitEnabling && query.state.error ? 5_000 : false),
  });
  const gitError = gitProbe.error instanceof APIError ? gitProbe.error.code : undefined;
  const gitVisible = gitProbe.isSuccess || gitError === "git_unavailable" || (gitEnabling && gitError !== "not_found");
  const permissions = access?.permissions ?? [];
  const visibleTabs = tabs.filter((t) => {
    if (t.key === "assistant") return assistant.data?.enabled === true;
    if (t.key === "console") return consoleAvailable;
    if (t.key === "statistics") return clusterId === "local";
    if (t.key === "mods") return modsAvailable;
    if (t.key === "modpacks") return modpacksAvailable;
    if (t.key === "capture") return captureTabVisible;
    if (t.key === "git") return gitVisible;
    if (t.key === "backups") return !gs?.spec.storage?.ephemeral;
    return true;
  });

  // If the active tab gets hidden once the template resolves, fall back
  // to Overview so the content area never goes blank. Adjusted directly
  // during render (not in an effect) — "overview" is always visible, so
  // this can't loop.
  if (!visibleTabs.some((t) => t.key === tab)) setTab("overview");

  // A freshly-created server is provisioning — land the user on Logs so
  // they can watch the install stream, rather than an empty Overview.
  // "Never been Running" = Pending/Starting with no startedAt (the
  // operator sets startedAt only on first reaching Running). Fires once,
  // after gs first loads, and never fights a manual tab click. Adjusted
  // directly during render (not in an effect), gated on autoTabApplied.
  const [autoTabApplied, setAutoTabApplied] = useState(requestedTab !== undefined);
  if (!autoTabApplied && gs) {
    setAutoTabApplied(true);
    const st = gs.status;
    if ((st?.phase === "Pending" || st?.phase === "Starting") && !st.startedAt) {
      setTab("logs");
    }
  }

  const statsAside = (
    <aside className="px-4 pt-4 lg:order-last lg:w-[232px] lg:shrink-0 lg:overflow-auto lg:py-4 lg:pl-0 lg:pr-6">
      <ServerStatCards gs={gs} vertical />
    </aside>
  );

  return (
    <div className="flex h-full flex-col">
      <header className="border-b border-border bg-background px-4 pt-2 md:px-6">
        <div className="flex flex-wrap items-center justify-between gap-3 pb-1">
          <div className="flex min-w-0 items-center gap-3">
            <GameIcon
              game={gs?.spec.templateRef.name}
              icon={tmpl?.spec.icon}
              code={gameCodes.get(gs?.spec.templateRef.name ?? "")}
              accentColor={tmpl?.spec.accentColor}
              size="sm"
            />
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-3">
                <h1 className="truncate font-mono text-base font-semibold text-foreground">{name}</h1>
                <PhaseChip phase={phase} asleep={asleep} />
                <div className="hidden flex-wrap items-center gap-2 text-xs text-muted md:flex">
                  <span>{intl.formatMessage({ id: "web.routes.server_detail.site_cluster", defaultMessage: "site: {cluster}", description: "Server detail: header line naming the cluster; {cluster} is the cluster name" }, { cluster: target.cluster })}</span><Dot />
                  {gs?.spec.templateRef.name && <span>{gs.spec.templateRef.name}</span>}
                  {version && <Dot />}{version && <span>{version}</span>}
                  {gs?.metadata.namespace && <><Dot /><span>{intl.formatMessage({ id: "web.routes.server_detail.ns_namespace", defaultMessage: "ns: {namespace}", description: "Server detail: header line naming the namespace; {namespace} is the namespace name" }, { namespace: gs.metadata.namespace })}</span></>}
                  {uptime !== "—" && <><Dot /><span>{intl.formatMessage({ id: "web.routes.server_detail.up_uptime", defaultMessage: "up {uptime}", description: "Server detail: header line with uptime; {uptime} is the formatted uptime" }, { uptime: uptime })}</span></>}
                </div>
              </div>
              {provisioning && progressMessage && (
                <div className="pt-1 flex items-center gap-1.5 text-xs text-warning">
                  <Loader2 className="h-3 w-3 animate-spin" />
                  <span>{capitalize(progressMessage)}</span>
                </div>
              )}
              {failed && (
                <div className="pt-1 flex items-center gap-1.5 text-xs text-danger">
                  <AlertTriangle className="h-3 w-3" />
                  <span>
                    {failureMessage ? capitalize(failureMessage) : intl.formatMessage({ id: "web.routes.server_detail.server_failed_to_start", defaultMessage: "The server failed to start.", description: "Server detail: shown when the server failed to start and gives no reason" })}
                  </span>
                </div>
              )}
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              className="rounded-full"
              size="sm"
              onPress={() => act.mutate("restart")}
              isDisabled={!access?.canControl || !running || act.isPending}
            >
              <RotateCw className="h-4 w-4" /> {intl.formatMessage({ id: "web.routes.server_detail.restart", defaultMessage: "Restart", description: "Server detail: header button that restarts the running server; disabled without control access; keep it short" })}</Button>
            <Button
              variant="outline"
              className="rounded-full"
              size="sm"
              onPress={() => act.mutate("stop")}
              isDisabled={!access?.canControl || (!running && !asleep && !provisioning) || act.isPending}
            >
              <Square className="h-4 w-4" /> {intl.formatMessage({ id: "web.routes.server_detail.stop", defaultMessage: "Stop", description: "Server detail: header button that stops the running or starting server, or puts a sleeping server to sleep fully; keep it short" })}</Button>
            {(provisioning || stopping) && (
              <Button
                variant="danger"
                className="rounded-full"
                size="sm"
                onPress={() => act.mutate("kill")}
                isDisabled={!access?.canControl || act.isPending}
              >
                <Skull className="h-4 w-4" /> {intl.formatMessage({ id: "web.routes.server_detail.kill", defaultMessage: "Kill", description: "Server detail: header button that force-kills a server stuck starting or stopping; keep it short" })}</Button>
            )}
            {asleep && (
              <Button
                variant="primary"
                className="rounded-full"
                size="sm"
                onPress={() => act.mutate("wake")}
                isDisabled={!access?.canControl || act.isPending}
              >
                <Sunrise className="h-4 w-4" /> {intl.formatMessage({ id: "web.routes.server_detail.wake", defaultMessage: "Wake", description: "Server detail: header button that wakes a sleeping server; disabled without control access; keep it short" })}</Button>
            )}
            {canStart && (
              <Button
                variant="outline"
                className="rounded-full"
                size="sm"
                onPress={() => act.mutate("start")}
                isDisabled={act.isPending}
              >
                <Play className="h-4 w-4" /> {intl.formatMessage({ id: "web.routes.server_detail.start", defaultMessage: "Start", description: "Server detail: header button that starts a stopped server; keep it short" })}</Button>
            )}
            {gs && (
              <ServerActionsMenu
                gs={gs}
                onDeleted={() => ignoreRejection(nav({ to: "/servers" }))}
              />
            )}
          </div>
        </div>

        {act.error && (
          <div className="pb-2">
            <ErrorBanner err={act.error} onDismiss={() => act.reset()} />
          </div>
        )}

        <nav className="-mb-px overflow-x-auto scrollbar-thin">
          <Tabs
            selectedKey={activeTab}
            onSelectionChange={(key) => selectTab(key as TabKey)}
            className="server-detail-tabs"
          >
            <Tabs.List aria-label={intl.formatMessage({ id: "web.routes.server_detail.server_detail_tabs", defaultMessage: "Server detail tabs", description: "Server detail: accessible label of the row of server tabs, read by screen readers; not shown as text" })}>
              {visibleTabs.map(({ key, label, icon: Icon }) => (
                <Tab key={key} id={key}>
                  <Icon className="h-4 w-4" />
                  {intl.formatMessage(label)}
                  <Tabs.Indicator />
                </Tab>
              ))}
            </Tabs.List>
          </Tabs>
        </nav>
      </header>

      <div className="flex-1 overflow-auto scrollbar-thin">
        <Suspense fallback={<TabFallback />}>
          {activeTab === "overview" && (
            <OverviewTab
              gs={gs}
              name={name}
              tmpl={tmpl}
              ns={ns}
              onViewAllEvents={() => setTab("events")}
              onOpenConsole={consoleAvailable ? () => setTab("console") : undefined}
            />
          )}
          {activeTab === "statistics" && <StatisticsTab name={name} ns={ns} />}
          {activeTab === "assistant" && (
            <div className="p-4 sm:p-6">
              <AssistantPanel scope={{ server: name, namespace: ns, cluster: clusterId }} />
            </div>
          )}
          {activeTab === "events"   && <EventsTab name={name} ns={ns} gs={gs} />}
          {(activeTab === "console" || activeTab === "logs") && (
            activeTab === "console" ? (
              <ConsoleTab name={name} ns={ns} aside={statsAside} />
            ) : (
              <LogsTab
                name={name}
                ns={ns}
                logPath={tmpl?.spec.logPath}
                phase={phase}
                progressMessage={progressMessage}
                aside={statsAside}
              />
            )
          )}
          {activeTab === "files"    && <FilesTab   name={name} ns={ns} path={filesPath ?? "/"} onNavigate={openFiles} ephemeral={gs?.spec.storage?.ephemeral} />}
          {activeTab === "git" && (
            <ServerGitTab
              target={target}
              offline={gitOffline}
              unavailable={!gitProbe.isSuccess}
              failure={gitError === "git_failed" || gitError === "git_dir" ? gitProbe.error : undefined}
              enabling={gitEnabling}
              canWrite={!!access?.canWrite}
              canPush={!!access?.isOwner || !!access?.isCollaborator || resourceCan(permissions, "servers:push")}
              canEnable={!!access?.isOwner || resourceCan(permissions, "*")}
            />
          )}
          {activeTab === "mods"     && <ModsTab    name={name} ns={ns} tmpl={tmpl} gs={gs} />}
          {activeTab === "modpacks" && <ModpacksTab name={name} ns={ns} tmpl={tmpl} />}
          {activeTab === "players"  && <PlayersTab name={name} ns={ns} tmpl={tmpl} />}
          {activeTab === "backups"  && <BackupsTab name={name} ns={ns} />}
          {activeTab === "capture"  && <CaptureWidget name={name} ns={ns} gs={gs} />}
          {activeTab === "settings" && (
            <SettingsTab gs={gs} name={name} ns={ns} onDirtyChange={setSettingsDirty} />
          )}
        </Suspense>
      </div>
    </div>
  );
}

function Dot() {
  const intl = useOptionalIntl();
  return <span className="text-muted/50">{intl.formatMessage({ id: "web.common.separator", defaultMessage: "·", description: "Separator character between items in a list, such as wizard steps" })}</span>;
}

function TabFallback() {
  const intl = useOptionalIntl();
  return (
    <div className="flex h-full items-center justify-center text-sm text-muted">{intl.formatMessage({ id: "web.routes.server_detail.loading", defaultMessage: "Loading…", description: "Server detail: loading text shown in the body of a tab while that tab's content is still loading" })}</div>
  );
}
