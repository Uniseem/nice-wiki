import type { Metadata } from "next";
import Link from "next/link";
import type { ReactNode } from "react";
import "./globals.css";

export const metadata: Metadata = { title: "nice-wiki", description: "个人知识库" };

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="zh-CN">
      <body>
        <header className="top"><Link href="/">nice-wiki</Link><nav><Link href="/admin">后台</Link></nav></header>
        <main className="shell">{children}</main>
      </body>
    </html>
  );
}
