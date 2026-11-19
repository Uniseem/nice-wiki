import type { Metadata } from "next";
import Link from "next/link";
import type { ReactNode } from "react";
import "./globals.css";

export const metadata: Metadata = { title: "nice-wiki", description: "个人知识库" };

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="zh-CN">
      <body>
        <a className="skip-link" href="#content">跳到内容</a>
        <header className="top"><div className="top-inner"><Link className="brand" href="/">nice-wiki</Link>
          <nav aria-label="主导航"><Link href="/">知识站</Link><Link href="/admin">后台</Link></nav></div></header>
        <main className="shell" id="content" tabIndex={-1}>{children}</main>
      </body>
    </html>
  );
}
