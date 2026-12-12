import type { ComponentPropsWithRef, TextareaHTMLAttributes } from "react";

export function Input({ className = "", ...props }: ComponentPropsWithRef<"input">) {
  return <input {...props} className={`input ${className}`.trim()} />;
}

export function TextArea({ className = "", ...props }: TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return <textarea {...props} className={`input textarea ${className}`.trim()} />;
}
