import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { lazy, Suspense, useState } from "react";
import { useOrgAdmin } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import { Act, Button, ErrorText } from "../../ui/kit";
import { alertQueries, useSetVulnAlerts } from "./data";

// The form loads when the dialog opens.
const AddChannel = lazy(() =>
  import("./AddChannel").then((m) => ({ default: m.AddChannel })),
);

/**
 * One ruled row where alerts matter, when they reach nobody: on Images
 * (`vulnerabilities`) that vulnerability alerts are off, with buttons that
 * turn them on, or that they only reach the Inbox for want of a channel;
 * on Status and a service's uptime settings (`down`) only the latter. Add
 * channel opens Settings, Alerts' form in a dialog. For the org's admins,
 * who can change both; nothing for anyone else, or once set up.
 */
export function AlertSetupHint({
  about,
}: {
  about: "vulnerabilities" | "down";
}) {
  return useOrgAdmin() ? <Hint about={about} /> : null;
}

function Hint({ about }: { about: "vulnerabilities" | "down" }) {
  const status = useQuery(alertQueries.vulns()).data;
  const set = useSetVulnAlerts();
  const org = useOrg();
  const [adding, setAdding] = useState(false);
  const off = about === "vulnerabilities" && status?.alert === "off";
  const noChannel = status?.has_channels === false;
  // The dialog stays open past the channel it added, which hides the row:
  // a webhook's signing secret is shown in it once. So it is the row's
  // sibling, in the same place either way, and keeps its state when the
  // row goes (a <dialog> is drawn in the top layer wherever it sits).
  return (
    <>
      {(off || noChannel) && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 border-y border-line py-2.5">
          <span className="inline-flex items-baseline gap-2.5">
            <span
              aria-hidden
              className={`inline-block size-[7px] flex-none rounded-full ${off ? "bg-off" : "bg-warn"}`}
            />
            {off
              ? "New vulnerabilities don't alert."
              : `${about === "down" ? "Down" : "Vulnerability"} alerts only reach the Inbox: no alert channels.`}
          </span>
          {off ? (
            <>
              <Act
                small
                cli="dock alerts vulns critical"
                disabled={set.isPending}
                onClick={() => set.mutate("critical")}
              >
                Alert on critical
              </Act>
              <Act
                small
                cli="dock alerts vulns high"
                disabled={set.isPending}
                onClick={() => set.mutate("high")}
              >
                Critical and high
              </Act>
              <ErrorText error={set.error} />
            </>
          ) : (
            <>
              <Button small onClick={() => setAdding(true)}>
                Add channel
              </Button>
              {about === "vulnerabilities" && (
                <Link to="/$org/settings/alerts" params={{ org }}>
                  Alert settings
                </Link>
              )}
            </>
          )}
        </div>
      )}
      {adding && (
        <Dialog title="Add alert channel" onClose={() => setAdding(false)} wide>
          <Suspense>
            <AddChannel scope="org" dialog onClose={() => setAdding(false)} />
          </Suspense>
        </Dialog>
      )}
    </>
  );
}
