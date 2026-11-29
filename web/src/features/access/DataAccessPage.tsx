import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTokens } from "../../data/queries";
import { until } from "../../ui/format";
import { Act, Button, ErrorText, Page } from "../../ui/kit";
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
import { GrantForm } from "./GrantForm";

// Settings › Data access (ADR 0115): who can read or change the data in
// the org's database services. Every grant of a Data panel level,
// Sensitive columns, Approver or Full access, with whom it is for; a
// grant made only for data access can be ended here, and more given to a
// group, a person or a token. The same grants show on the Groups page and
// a token's row.

/** The roles this page gives: what data access is made of. */
const dataRoles = {
  roles: ["data", "sensitive", "approver"],
  perms: "data.",
} as const;

/** Rows shown before "Show all": the page stays light in a big org. */
const shownRows = 200;

/** Grants this page ends: those made for data access only. Full access
 * and an org's own roles give more than that. */
const endsHere = (g: DataGrant["grant"]) =>
  !g.custom &&
  (g.role.startsWith("data:") ||
    g.role === "sensitive" ||
    g.role === "approver");

/** Whom a new grant is for, as the holder select's value: "group:Developers". */
type Holder = `${DataGrant["holder_kind"]}:${string}`;

export function DataAccessPage() {
  const grants = useSuspenseQuery(accessQueries.dataGrants()).data;
  const roleName = useRoleName();
  const revoke = useRevokeGrant();
  const [all, setAll] = useState(false);
  const shown = all ? grants : grants.slice(0, shownRows);
  return (
    <>
      <OrgSettingsBar />
      <Page>
        <section aria-label="Who has data access" className="overflow-x-auto">
          <table>
            <thead>
              <tr>
                <th>Who</th>
                <th>Level</th>
                <th>Sensitive columns</th>
                <th>Approves changes</th>
                <th>On</th>
                <th>From</th>
                <th aria-label="End" />
              </tr>
            </thead>
            <tbody>
              {shown.map((g) => (
                <tr key={g.grant.id}>
                  <td className="py-2">
                    {g.holder_kind === "token" ? `◇ ${g.holder}` : g.holder}
                  </td>
                  <td className="py-2">
                    {g.level === "none" ? (
                      <span className="text-faint">-</span>
                    ) : g.level === "write" && g.sensitive ? (
                      "full"
                    ) : (
                      g.level
                    )}
                  </td>
                  <td className="py-2">
                    {g.sensitive ? (
                      "visible"
                    ) : (
                      <span className="text-faint">masked</span>
                    )}
                  </td>
                  <td className="py-2">
                    {g.approve ? "yes" : <span className="text-faint">no</span>}
                  </td>
                  <td className="py-2 text-sec">
                    {grantPlace(g.grant)}
                    {g.grant.expires_at && (
                      <span
                        className="text-mut"
                        title={new Date(g.grant.expires_at).toLocaleString()}
                      >
                        {" "}
                        for {until(g.grant.expires_at)}
                      </span>
                    )}
                  </td>
                  <td className="py-2 text-mut" title={g.grant.role}>
                    {roleName(g.grant.role)}
                    {g.grant.via === "data policy" && " (from the old policy)"}
                  </td>
                  <td className="py-2 text-right">
                    {endsHere(g.grant) && (
                      <Act
                        small
                        cli={`dock grant revoke ${g.grant.id}`}
                        disabled={revoke.isPending}
                        onClick={() => revoke.mutate(g.grant.id)}
                      >
                        End
                      </Act>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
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

        <GiveDataAccess />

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

/** Give a group, a person or a token a Data panel role. */
function GiveDataAccess() {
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
  // One that left the list since (a revoked token, a removed member) is
  // no choice: pick again.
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
    <section aria-label="Give data access" className="flex flex-col gap-2.5">
      <label className="flex w-fit flex-col gap-1.5">
        <span className="text-xs text-faint">Give data access to</span>
        <select
          className="field"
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
      </label>
      {picked && (
        <GrantForm
          key={picked}
          cli={cli}
          only={dataRoles}
          pending={action.isPending}
          error={action.error}
          onGrant={(grant) => {
            if (kind === "group") grantGroup.mutate({ group: name, grant });
            else if (kind === "person")
              grantMember.mutate({ member: name, grant });
            else grantAgent.mutate({ token: name, grant });
          }}
        />
      )}
    </section>
  );
}

/** A holder select value's kind and name. */
function splitHolder(h: Holder): [DataGrant["holder_kind"], string] {
  const i = h.indexOf(":");
  return [h.slice(0, i) as DataGrant["holder_kind"], h.slice(i + 1)];
}

/** A name as the CLI takes it: quoted when it has a space. */
const quoted = (s: string) => (s.includes(" ") ? `"${s}"` : s);
