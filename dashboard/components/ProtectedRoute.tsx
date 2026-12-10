"use client"

import { useAuth } from "@/context/AuthContext";
import { useRouter } from "next/navigation";
import { ReactNode, useEffect } from "react";

export function ProtectedRoute({ children }: { children: ReactNode }) {
  const { authenticated, loading } = useAuth();
  const router = useRouter();
  
  useEffect(() => {
    if (!loading && !authenticated) {
      router.replace("/");
    }
  }, [loading, authenticated, router]);
  
  if (loading) {
    return (
      <div>Checking Session....</div>
    );
  }
  
  if (!authenticated) {
    return null;
  }
  
  return <>{children}</>
}