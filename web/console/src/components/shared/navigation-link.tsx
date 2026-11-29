import { Link, type LinkProps } from "react-router";
import type { VariantProps } from "class-variance-authority";
import { buttonVariants } from "@/components/ui/button";
import { useIntentPrefetch } from "@/lib/route-prefetch";
import { cn } from "@/lib/utils";

export function NavigationLink({
  variant = "outline",
  size = "sm",
  className,
  onMouseEnter,
  onMouseLeave,
  onFocus,
  ...props
}: LinkProps & VariantProps<typeof buttonVariants>) {
  const prefetch = useIntentPrefetch(props.to);
  return (
    <Link
      className={cn(buttonVariants({ variant, size }), className)}
      onMouseEnter={(event) => {
        prefetch.onMouseEnter();
        onMouseEnter?.(event);
      }}
      onMouseLeave={(event) => {
        prefetch.onMouseLeave();
        onMouseLeave?.(event);
      }}
      onFocus={(event) => {
        prefetch.onFocus();
        onFocus?.(event);
      }}
      {...props}
    />
  );
}
