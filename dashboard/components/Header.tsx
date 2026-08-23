"use client";

import { useAuth } from "@/context/AuthContext";
import { Button } from "./ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "./ui/dropdown-menu";
import { SidebarIcon } from "lucide-react";

export default function Header() {
  const { loading, user, logout } = useAuth();
  
  return (
    <header className="w-full sticky top-0  flex items-center justify-between p-4 px-10 border-b border-border mb-5">
      <div className="font-serif tracking-wider text-3xl">
        Flux
      </div>
      
      <div className="flex gap-4 items-center">
        {loading ? null : user.name && (
          
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button>
                <div className="flex justify-center items-center p-1 bg-zinc-200 rounded-full w-10 h-10 cursor-pointer">{user.name[0].toUpperCase()}</div>
              </button>
            </DropdownMenuTrigger>
            
            <DropdownMenuContent className="-translate-x-10 rounded-sm">
              <DropdownMenuItem className="text-sm cursor-pointer rounded-xs hover:bg-destructive/10 hover:text-destructive" onClick={() => logout()}>
                Logout
                <SidebarIcon/>
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        )
          // : (
          // <Button size='lg' className="text-sm p-4 cursor-pointer">Sign In</Button>
          // )
        }

      </div>
    </header>
  )
}
