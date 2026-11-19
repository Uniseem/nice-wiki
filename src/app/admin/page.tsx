import { cookies } from "next/headers";
import { SignIn, SignOut } from "@/components/sign-in";
import { hasSession, isInitialized, sessionCookie, setupTokenRequired } from "@/server/auth";

export const dynamic = "force-dynamic";

export default async function Admin() {
  const jar = await cookies();
  if (!hasSession(jar.get(sessionCookie)?.value)) {
    return <SignIn setup={!isInitialized()} tokenRequired={setupTokenRequired()} />;
  }
  return <section className="panel row"><h1>管理后台</h1><SignOut /></section>;
}
