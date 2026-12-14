import { useEffect, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Button } from "@heroui/react";
import type { ChatGPTLogin } from "@/lib/assistant";
import { errorTextIntl } from "@/lib/errors";
import { useOptionalIntl } from "@/lib/i18n/format";

const CHATGPT_LOGIN_TIMEOUT_MS = 15 * 60_000;
const CHATGPT_POLL_MS = 3_000;

export function ChatGPTSignIn({ connected, start, stop }: { connected: boolean; start: () => Promise<ChatGPTLogin>; stop: () => Promise<void> }) {
  const intl = useOptionalIntl();
  const qc = useQueryClient();
  const [login, setLogin] = useState<(ChatGPTLogin & { expiresAt: number }) | null>(null);
  const begin = useMutation({
    mutationFn: start,
    onSuccess: (next) => setLogin({ ...next, expiresAt: Date.now() + CHATGPT_LOGIN_TIMEOUT_MS }),
  });
  const { mutate: finish, isPending: finishing, error: finishError } = useMutation({
    mutationFn: stop,
    onSettled: () => {
      setLogin(null);
      void qc.invalidateQueries({ queryKey: ["ai", "status"] });
    },
  });

  useEffect(() => {
    if (!login || connected) return;
    const timer = setInterval(() => {
      if (Date.now() >= login.expiresAt) setLogin(null);
      else void qc.invalidateQueries({ queryKey: ["ai", "status"] });
    }, CHATGPT_POLL_MS);
    return () => clearInterval(timer);
  }, [login, connected, qc]);

  const waiting = !!login && !connected;

  return (
    <div className="flex flex-wrap items-center gap-3 py-3.5">
      {waiting && (
        <div className="w-full space-y-2 text-sm">
          <div className="text-xs text-muted">{intl.formatMessage({ id: "web.routes.integrations.chatgpt_code_hint", defaultMessage: "Open the link in a new tab and enter the code below.", description: "Integrations settings: instruction above the ChatGPT sign-in link and code" })}</div>
          <a href={login.verificationUrl} target="_blank" rel="noopener noreferrer" className="block break-all text-accent underline">{login.verificationUrl}</a>
          <code className="block font-mono text-lg tracking-widest">{login.userCode}</code>
          <div className="text-xs text-muted">{intl.formatMessage({ id: "web.routes.integrations.chatgpt_waiting", defaultMessage: "Waiting for you to finish signing in…", description: "Integrations settings: status under the ChatGPT sign-in code while the sign-in is pending" })}</div>
        </div>
      )}
      {!connected && !waiting && (
        <Button variant="secondary" size="sm" isPending={begin.isPending} onPress={() => begin.mutate()}>
          {intl.formatMessage({ id: "web.routes.integrations.chatgpt_sign_in", defaultMessage: "Sign in with ChatGPT", description: "Integrations settings: button that starts ChatGPT sign-in" })}
        </Button>
      )}
      {connected && (
        <Button variant="danger" size="sm" isPending={finishing} onPress={() => finish()}>
          {intl.formatMessage({ id: "web.routes.integrations.chatgpt_disconnect", defaultMessage: "Disconnect", description: "Integrations settings: button that disconnects the selected ChatGPT account" })}
        </Button>
      )}
      {waiting && (
        <Button variant="ghost" size="sm" isPending={finishing} onPress={() => finish()}>{intl.formatMessage({ id: "web.routes.integrations.cancel", defaultMessage: "Cancel", description: "Integrations settings: button that closes the Linear API key form" })}</Button>
      )}
      {(begin.error || finishError) && <div className="w-full text-xs text-danger">{errorTextIntl(intl, begin.error ?? finishError)}</div>}
    </div>
  );
}
