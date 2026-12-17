import Link from "next/link";
import { Empty } from "@/components/ui";

export default function KeyNotFound() {
  return (
    <Empty title="No such key">
      <Link href="/keys" className="hover:text-ink">
        Back to API keys
      </Link>
    </Empty>
  );
}
