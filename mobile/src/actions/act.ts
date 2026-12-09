import { useMutation, useQueryClient } from "@tanstack/react-query";
import type { Account } from "../api/accounts.ts";
import { owner } from "./owner.ts";

/**
 * Runs an action on an account once its owner confirms it on the phone,
 * then refetches that account's queries. `run(prompt)` resolves to the
 * action's result, or undefined when they cancelled; `error` is what went
 * wrong, for a Failure line.
 */
export function useAct<T>(
  account: Account | undefined,
  call: () => Promise<T>,
) {
  const client = useQueryClient();
  const mutation = useMutation({
    mutationFn: async (prompt: string) => {
      if (!(await owner(prompt))) return undefined;
      return { result: await call() };
    },
    onSuccess: (done) => {
      if (done && account) {
        void client.invalidateQueries({
          predicate: (q) => q.queryKey[1] === account.key,
        });
      }
    },
  });
  return {
    run: (prompt: string) =>
      mutation.mutateAsync(prompt).catch(() => undefined),
    pending: mutation.isPending,
    error: mutation.error,
    done: mutation.data,
    reset: mutation.reset,
  };
}
