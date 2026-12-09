import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useRef } from "react";
import type { Account } from "../api/accounts.ts";
import { owner } from "./owner.ts";

/**
 * Runs an action on an account once its owner confirms it on the phone,
 * then refetches that account's queries. `run(prompt)` resolves to the
 * action's result, or undefined when they cancelled or one already runs;
 * `error` is what went wrong, for a Failure line.
 */
export function useAct<T>(
  account: Account | undefined,
  call: () => Promise<T>,
) {
  const client = useQueryClient();
  const running = useRef(false);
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
    run: async (prompt: string) => {
      if (running.current) return undefined;
      running.current = true;
      try {
        return await mutation.mutateAsync(prompt);
      } catch {
        return undefined;
      } finally {
        running.current = false;
      }
    },
    pending: mutation.isPending,
    error: mutation.error,
    done: mutation.data,
    reset: mutation.reset,
  };
}
