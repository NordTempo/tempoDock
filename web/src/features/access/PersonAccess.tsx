import { useState } from "react";
import { Dialog } from "../../ui/Dialog";
import { Act, Button, ErrorText, SectionHead } from "../../ui/kit";
import { AccessView } from "./AccessView";
import {
  grantPlace,
  useGrantMember,
  useGrants,
  useRevokeGrant,
  useRoleName,
} from "./data";
import { GrantDialog } from "./GrantDialog";

/**
 * One member's access (ADR 0080), over the Members page: what they can do
 * in each environment, and the roles given to them alone.
 */
export function PersonAccess({
  email,
  onClose,
}: {
  email: string;
  onClose: () => void;
}) {
  const grants = useGrants().filter((g) => g.user === email);
  const grant = useGrantMember();
  const revoke = useRevokeGrant();
  const roleName = useRoleName();
  const [giving, setGiving] = useState(false);
  return (
    <Dialog
      title={`Access of ${email}`}
      className="m-auto max-w-[860px]"
      onClose={onClose}
    >
      <div className="flex flex-col gap-6">
        <section aria-labelledby="own-grants">
          <SectionHead
            id="own-grants"
            right={
              <Button small onClick={() => setGiving(true)}>
                Give a role
              </Button>
            }
          >
            Roles given to them alone
          </SectionHead>
          {grants.length === 0 ? (
            <p className="text-mut">None: their groups decide.</p>
          ) : (
            <ul className="panel flex flex-col">
              {grants.map((g) => (
                <li
                  key={g.id}
                  className="flex items-center justify-between gap-2 border-b border-soft py-1.5"
                >
                  <span>
                    <span title={g.role}>{roleName(g.role)}</span>{" "}
                    <span className="text-mut">on {grantPlace(g)}</span>
                  </span>
                  <Act
                    small
                    cli={`dock grant revoke ${g.id}`}
                    disabled={revoke.isPending}
                    onClick={() => revoke.mutate(g.id)}
                  >
                    Remove
                  </Act>
                </li>
              ))}
            </ul>
          )}
          <ErrorText error={revoke.error} />
        </section>
        <section aria-labelledby="can">
          <SectionHead id="can">What they can do</SectionHead>
          <AccessView who={email} />
        </section>
      </div>
      {giving && (
        <GrantDialog
          title={`Give ${email} a role`}
          cli={`dock grant ${email}`}
          pending={grant.isPending}
          error={grant.error}
          onGrant={(g) =>
            grant.mutate(
              { member: email, grant: g },
              { onSuccess: () => setGiving(false) },
            )
          }
          onClose={() => {
            grant.reset();
            setGiving(false);
          }}
        />
      )}
    </Dialog>
  );
}
