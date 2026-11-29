import { QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "react-router";
import { Gate } from "./Gate";
import { queryClient } from "./queryClient";
import { router } from "./router";

/**
 * App is the root component of the SPA: the query cache, the sign-in gate,
 * and the router for a signed-in person.
 */
export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <Gate>
        <RouterProvider router={router} />
      </Gate>
    </QueryClientProvider>
  );
}
