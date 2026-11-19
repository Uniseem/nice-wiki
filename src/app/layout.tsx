import type { Metadata } from "next";
import Link from "next/link";
import type { ReactNode } from "react";
import { AskBackdrop } from "@/components/ask-backdrop";
import "./globals.css";

export const metadata: Metadata = { title: "nice-wiki", description: "个人知识库" };

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="zh-CN">
      <body>
        <AskBackdrop />
        <a className="skip-link" href="#content">跳到内容</a>
        <header className="top"><div className="top-inner">
          <div className="brand-group"><Link className="brand" href="/" aria-label="nice-wiki 首页">
            <img src="/icon.svg" alt="" width={32} height={32} /><span>nice-wiki</span>
          </Link><Link className="home-link" href="/">首页</Link></div>
          <nav aria-label="主导航"><Link href="/admin">后台</Link></nav>
        </div></header>
        <main className="shell" id="content" tabIndex={-1}>{children}</main>
      </body>
    </html>
  );
}
