"use client";

import { useRef, type ReactNode } from "react";

export function ReadingDrawer({ children }: { children: ReactNode }) {
  const drawer = useRef<HTMLDialogElement>(null);
  return <div className="reading-drawer-control">
    <button className="reading-menu" type="button" aria-label="打开文档树" aria-haspopup="dialog" onClick={() => drawer.current?.showModal()}>
      <i aria-hidden="true" />
    </button>
    <dialog className="reading-drawer" ref={drawer} aria-label="文档树" onClick={(event) => {
      if (event.target === event.currentTarget || (event.target instanceof Element && event.target.closest("a") &&
        !event.ctrlKey && !event.metaKey && !event.shiftKey && !event.altKey)) drawer.current?.close();
    }}>
      <div className="reading-drawer-panel"><button className="secondary" type="button" onClick={() => drawer.current?.close()}>关闭</button>{children}</div>
    </dialog>
  </div>;
}
