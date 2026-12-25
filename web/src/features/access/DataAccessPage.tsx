import { useSuspenseQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useTokens } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { until } from "../../ui/format";
import { Act, Button, ErrorText, Long, Page, Panel } from "../../ui/kit";
import { Field } from "../create/form";
import { orgQueries } from "../org/data";
import { OrgSettingsBar } from "../org/SettingsBar";
import {
  accessQueries,
  type DataGrant,
  grantPlace,
  useGrantAgent,
  useGrantGroup,
  useGrantMember,
  useGroups,
  useRevokeGrant,
  useRoleName,
} from "./data";
import { GrantDialog } from "./GrantDialog";

// Settings › Data access (ADR 0115): who can read or change the data in

const dataRoles = {
  roles: ["data", "sensitive", "approver"],
  perms: "data.",
} as const;

const shownRows = 200;

const endsHere = (g: DataGrant["grant"]) =>
  !g.custom &&
  (g.role.startsWith("data:") ||
    g.role === "sensitive" ||
    g.role === "approver");

type Holder = `${DataGrant["holder_kind"]}:${string}`;

export function DataAccessPage() {
  const grants = useSuspenseQuery(accessQueries.dataGrants()).data;
  const roleName = useRoleName();
  const revoke = useRevokeGrant();
  const [all, setAll] = useState(false);
  const [giving, setGiving] = useState(false);
  const org = useOrg();
  useShortcuts([
    { key: "n", label: "give data access", run: () => setGiving(true) },
  ]);
  const shown = all ? grants : grants.slice(0, shownRows);
  return (
    <>
      <OrgSettingsBar
        actions={
          <Button primary onClick={() => setGiving(true)}>
            Give access <kbd>N</kbd>
          </Button>
        }
      />
      <Page>
        <section aria-label="Who has data access">
          <Panel className="@container">
            <table>
              <thead>
                <tr>
                  <th>Who</th>
                  <th>Level</th>
                  <th className="@max-[880px]:hidden">Sensitive columns</th>
                  <th className="@max-[880px]:hidden">Approves changes</th>
                  <th className="@max-[880px]:hidden">On</th>
                  <th className="@max-[880px]:hidden">From</th>
                  <th aria-label="Remove" />
                </tr>
              </thead>
              <tbody>
                {shown.map((g) => (
                  <tr key={g.grant.id}>
                    <td className="py-2 @max-[880px]:w-full @max-[880px]:wrap-anywhere @max-[880px]:whitespace-normal">
                      <Long className="@max-[880px]:w-auto @max-[880px]:max-w-none max-w-[clamp(160px,20cqw,280px)]">
                        {g.holder_kind === "group" ? (
                          <Link
                            to="/$org/settings/groups"
                            params={{ org }}
                            search={{ group: g.holder }}
                            className="hover:underline"
                          >
                            {g.holder}
                          </Link>
                        ) : g.holder_kind === "token" ? (
                          `◇ ${g.holder}`
                        ) : (
                          g.holder
                        )}
                      </Long>
                      <span className="block text-2xs text-mut @min-[880px]:hidden">
                        {[
                          `${grantPlace(g.grant)}${g.grant.expires_at ? ` for ${until(g.grant.expires_at)}` : ""}`,
                          roleName(g.grant.role),
                          g.sensitive && "sensitive columns",
                          g.approve && "approves changes",
                        ]
                          .filter(Boolean)
                          .join(" · ")}
                      </span>
                    </td>
                    <td className="py-2">
                      {g.level === "none" ? (
                        <span className="text-faint">·</span>
                      ) : g.level === "write" && g.sensitive ? (
                        "full"
                      ) : (
                        g.level
                      )}
                    </td>
                    <td className="py-2 @max-[880px]:hidden">
                      {g.sensitive ? (
                        "visible"
                      ) : (
                        <span className="text-faint">masked</span>
                      )}
                    </td>
                    <td className="py-2 @max-[880px]:hidden">
                      {g.approve ? (
                        "yes"
                      ) : (
                        <span className="text-faint">no</span>
                      )}
                    </td>
                    <td className="py-2 text-sec @max-[880px]:hidden">
                      <Long className="@max-[880px]:w-auto @max-[880px]:max-w-none max-w-[144px] @min-[890px]:max-w-[180px]">
                        {grantPlace(g.grant)}
                        {g.grant.expires_at && (
                          <span
                            className="text-mut"
                            title={new Date(
                              g.grant.expires_at,
                            ).toLocaleString()}
                          >
                            {" "}
                            for {until(g.grant.expires_at)}
                          </span>
                        )}
                      </Long>
                    </td>
                    <td
                      className="py-2 text-mut @max-[880px]:hidden"
                      title={g.grant.role}
                    >
                      {roleName(g.grant.role)}
                      {g.grant.via === "data policy" &&
                        " (from the old policy)"}
                    </td>
                    <td className="py-1.5 text-right @min-[880px]:w-full">
                      {endsHere(g.grant) && (
                        <Act
                          small
                          cli={`dock grant revoke ${g.grant.id}`}
                          disabled={revoke.isPending}
                          onClick={() => revoke.mutate(g.grant.id)}
                        >
                          Remove
                        </Act>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </Panel>
          {shown.length < grants.length && (
            <Button small className="mt-2" onClick={() => setAll(true)}>
              Show all {grants.length}
            </Button>
          )}
          {grants.length === 0 && (
            <p className="py-2 text-mut">
              Nobody has access to databases' data yet.
            </p>
          )}
          {revoke.error && <ErrorText error={revoke.error} />}
        </section>

        {giving && <GiveDataAccess onClose={() => setGiving(false)} />}

        <details className="max-w-[760px] text-sec">
          <summary className="w-fit cursor-pointer">
            How data access works
          </summary>
          <ul className="mt-2 flex list-disc flex-col gap-1.5 pl-5 leading-relaxed">
            <li>
              Data panel levels add up: schema shows tables and columns, read
              browses rows and runs read-only SQL, propose drafts changes for
              someone to approve, write commits one's own changes, full also
              shows sensitive columns, sets the panel up and marks them.
            </li>
            <li>
              Sensitive columns shows the columns marked sensitive beside a
              lower level. Everyone else sees them masked; every reveal is in
              the activity log.
            </li>
            <li>Approver and Full access approve other people's changes.</li>
            <li>
              A grant applies where it is given: the organization, a project or
              one environment, and for the environment kinds it names.
            </li>
            <li>
              Tokens only propose changes on production, and never get more than
              the person who made them holds there now. Your own agents use your
              access, as far as your agent setting lets them.
            </li>
          </ul>
        </details>
      </Page>
    </>
  );
}

function GiveDataAccess({ onClose }: { onClose: () => void }) {
  const groups = useGroups();
  const members = useSuspenseQuery(orgQueries.members()).data;
  const tokens = useTokens().filter(
    (t) => t.origin === "manual" && !t.revoked_at,
  );
  const [holder, setHolder] = useState<Holder>(
    `group:${groups.find((g) => g.name === "Developers")?.name ?? groups[0]?.name ?? ""}`,
  );
  const grantGroup = useGrantGroup();
  const grantMember = useGrantMember();
  const grantAgent = useGrantAgent();
  const options = new Set<string>([
    ...groups.map((g) => `group:${g.name}`),
    ...members.map((m) => `person:${m.email}`),
    ...tokens.map((t) => `token:${t.name}`),
  ]);
  const picked = options.has(holder) ? holder : "";
  const [kind, name] = picked ? splitHolder(picked) : ["group" as const, ""];
  const action =
    kind === "group"
      ? grantGroup
      : kind === "person"
        ? grantMember
        : grantAgent;
  const cli =
    kind === "group"
      ? `dock group grant ${quoted(name)}`
      : kind === "person"
        ? `dock grant ${name}`
        : `dock token grant ${name}`;
  return (
    <GrantDialog
      title="Give data access"
      cli={cli}
      only={dataRoles}
      pending={action.isPending}
      error={action.error}
      blocked={!picked}
      onGrant={(grant) => {
        const closing = { onSuccess: onClose };
        if (kind === "group")
          grantGroup.mutate({ group: name, grant }, closing);
        else if (kind === "person")
          grantMember.mutate({ member: name, grant }, closing);
        else grantAgent.mutate({ token: name, grant }, closing);
      }}
      onClose={onClose}
    >
      <Field label="Who">
        <select
          className="field w-full"
          value={picked}
          onChange={(e) => setHolder(e.target.value as Holder)}
        >
          {!picked && <option value="">Pick who</option>}
          <optgroup label="Groups">
            {groups.map((g) => (
              <option key={g.id} value={`group:${g.name}`}>
                {g.name}
              </option>
            ))}
          </optgroup>
          <optgroup label="People">
            {members.map((m) => (
              <option key={m.id} value={`person:${m.email}`}>
                {m.email}
              </option>
            ))}
          </optgroup>
          {tokens.length > 0 && (
            <optgroup label="Tokens">
              {tokens.map((t) => (
                <option key={t.id} value={`token:${t.name}`}>
                  {t.name}
                </option>
              ))}
            </optgroup>
          )}
        </select>
      </Field>
    </GrantDialog>
  );
}

function splitHolder(h: Holder): [DataGrant["holder_kind"], string] {
  const i = h.indexOf(":");
  return [h.slice(0, i) as DataGrant["holder_kind"], h.slice(i + 1)];
}

const quoted = (s: string) => (s.includes(" ") ? `"${s}"` : s);
