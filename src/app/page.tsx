import Link from "next/link";

export default function Home() {
  return <section className="panel"><h1>nice-wiki</h1><Link href="/admin">打开后台</Link></section>;
}
