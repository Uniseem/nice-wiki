import { cookies } from "next/headers";
import { hasSession, sessionCookie } from "./auth";

export async function viewerIsOwner() {
  const jar = await cookies();
  return hasSession(jar.get(sessionCookie)?.value);
}
